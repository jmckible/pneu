// touch.js — the phone's touch controls (docs/phone.md, "As built: step
// 3c"). Only the phone's pages load it (base.html); the desk never does.
//
// A list row's actions are a sheet a press and hold opens. The press is
// pointer events: a finger that moves past the slop, or that the browser
// takes for a scroll (pointercancel, a scroll of the page), is not a
// hold, and the click a hold's lift may still produce is swallowed, so a
// hold never opens the row as a tap does. A sheet, the tube's and
// search's included, acts only on a press that went down on it after it
// opened: the finger still down from the hold lifts over it, and that
// lift must neither pick an item nor count as a tap outside.
//
// The rows also take a swipe left (docs/phone-local.md "Swipe (3c)"): the
// same press, which is a tap, a hold, a swipe or nothing, decided once.
// What it does is the row's usual, Archive or Trash (swipeAct). Noise's
// rows take one right as well, on the lists of inbox mail: one step
// further out (swipeRight).
// swiping draws it, for the online pages and the local inbox both.
//
// The lists' one way to sync is a pull (Pull, pulling), the online pages'
// and the local inbox's.
//
// The pure half (Press, Pull, rowActions, threadMore, usual, levelIcon,
// doneText, laterWords) runs under node (web/touch.test.js); app.js wires the rest to the
// page, as it does attn.js's chooser.
//
// The strip's buttons and the sheets' items show icons cloned from the
// page's one set (base.html phone-icons, by station-ico name); none is
// built here.
//
// The local inbox's shell links this file too (shell.html), for the
// sheet, the hold and the words. On its document it touches neither
// sessionStorage nor the page's transitions until an admitted shell
// starts it (start), and it pops only onto rows already painted.
(function (root) {
  'use strict';

  var own = Object.prototype.hasOwnProperty;
  var tri = typeof module === 'object' && module.exports ? require('./triage.js') : (root.Pneu && root.Pneu.triage);

  // HOLD_MS: how long a still finger opens the row's sheet (iOS's own
  // long press is about this). SLOP_PX: how far a finger may drift and
  // still be holding, not scrolling. CLICK_GUARD_MS: how long after a
  // hold's lift its click is still swallowed. LIFT_MS: how long after the
  // last finger is off the page the rest of its lift, the pointer's own
  // event and the click, may still come.
  var HOLD_MS = 500;
  var SLOP_PX = 10;
  var CLICK_GUARD_MS = 800;
  var LIFT_MS = 100;

  // A swipe: how many times as far across as down a finger leaves the
  // slop (ACROSS), and how near the page's edge it may not have come down
  // (EDGE_PX: iOS's back and forward start there). Letting go takes the
  // row past LET_PART of its width, or past FLICK_PX at FLICK_SPEED (px a
  // ms) or more, over the whole of the last FLICK_MS.
  var ACROSS = 1.5, EDGE_PX = 24;
  var LET_PART = 0.4, FLICK_PX = 64, FLICK_SPEED = 0.5, FLICK_MS = 100;
  // How long a swiped row takes to go back, phone-sheets.css's transition.
  var BACK_MS = 200;

  // swipes: left on any row that may be swiped, right only with right.
  function swipes(dx, dy, right) { return (dx < 0 || !!right && dx > 0) && Math.abs(dx) >= ACROSS * Math.abs(dy); }
  // letsGo: a row of width, far to the left (px, negative) with the finger
  // at speed, is taken when it is let go. One to the right (far positive)
  // is taken by the distance alone, never by a flick: on Noise its act is
  // Spam, which teaches Gmail about the sender, and an Undo may not unteach
  // it.
  function letsGo(far, width, speed) {
    if (far > 0) return far >= LET_PART * width;
    return -far >= LET_PART * width || -far > FLICK_PX && -speed >= FLICK_SPEED;
  }

  // Press is one finger on a row, from down to its end: the hold fires
  // when HOLD_MS have passed (the caller's timer: one clock) with the
  // finger still down within SLOP_PX; a move past it, a cancel (the
  // browser took the touch for a scroll) or a lift before then ends it
  // as nothing. Only the pointer that went down is followed; a second
  // finger ends it. Times are ms, positions px.
  //
  // With room given to down, a finger that leaves the slop to the left, or
  // to the right where room.right says the row takes that, swipes instead:
  // far is how far it has taken the row (negative to the left), until the
  // lift or the press's end, and way (-1 left, 1 right) is decided once:
  // back past where it began, the row is only at rest. It can't hold from
  // then on, nor swipe once it has.
  //
  // lifts are those no click has answered yet, in their order, each {id
  // (the pointer), at, mine (it held or swiped, however that ended: its
  // click is swallowed), row (what it was on, as the caller names it)}.
  // swept is the last pointer whose swipe ended before its lift was heard
  // of, until it is or goes down again: {id, row, due (that lift is still
  // to come)}. Without room the list tells no pointers apart, and has one
  // lift, of '': the last hold's.
  function Press() {
    this.on = false;
    this.fired = false;
    this.swiping = false;
    this.far = 0;
    this.way = -1;
    this.width = 0;   // the row's, 0 when this press can't swipe
    this.right = false;
    this.trail = [];  // where the swipe was lately: [{x, at}]
    this.id = null;
    this.x = 0;
    this.y = 0;
    this.row = undefined;
    this.apart = false; // room was given
    this.lifts = [];
    this.swept = null;
  }

  // down starts a press; a second finger while one is down ends both.
  // room is {page, row, right}, the widths of the page and of a row that
  // may be swiped (0: not this one), where rows are, and whether it may go
  // right too; row is what it is on.
  Press.prototype.down = function (id, x, y, room, row) {
    if (this.on) { this.end(); return false; }
    this.on = true;
    this.fired = false;
    this.width = 0;
    this.right = !!room && !!room.right;
    this.apart = !!room;
    if (room) {
      this.forget(id); // its click from here on is this press's
      if (this.swept && this.swept.id === id) this.swept = null;
      if (x > EDGE_PX && x < room.page - EDGE_PX) this.width = room.row;
    }
    this.id = id;
    this.row = row;
    this.x = x;
    this.y = y;
    return true;
  };

  // move reports whether it ended the press: the finger left the slop,
  // and not to swipe. at is the event's own time.
  Press.prototype.move = function (id, x, y, at) {
    if (!this.on || id !== this.id || this.fired) return false;
    var dx = x - this.x, dy = y - this.y;
    if (!this.swiping) {
      if (dx * dx + dy * dy <= SLOP_PX * SLOP_PX) return false;
      if (!(this.width > 0) || !swipes(dx, dy, this.right)) {
        this.end();
        return true;
      }
      this.swiping = true;
      this.way = dx < 0 ? -1 : 1;
      this.trail = [];
    }
    this.track(x, at);
    return false;
  };

  Press.prototype.track = function (x, at) {
    this.far = this.way < 0 ? Math.min(0, x - this.x) : Math.max(0, x - this.x);
    this.trail.push({ x: x, at: at });
    while (this.trail.length > 1 && at - this.trail[1].at >= FLICK_MS) this.trail.shift();
  };

  // speed is the finger's at the trail's end, px a ms, over the last
  // FLICK_MS. The trail begins with where it was last seen before them: it
  // rested there, since a finger at rest sends nothing. And a finger on its
  // way back is no faster than it has gone since that rest.
  Press.prototype.speed = function () { return speedOf(this.trail); };

  // speedOf is a trail's ([{x, at}], oldest first) speed at its end.
  function speedOf(t) {
    var to = t[t.length - 1];
    var since = function (p) { return to.at > p.at ? (to.x - p.x) / Math.min(to.at - p.at, FLICK_MS) : 0; };
    var all = since(t[0]);
    return t.length > 1 && to.at - t[0].at > FLICK_MS ? Math.max(all, since(t[1])) : all;
  }

  // past: let go of here, with the finger still, the row is taken.
  Press.prototype.past = function () { return this.swiping && letsGo(this.far, this.width, 0); };

  // due is the hold's timer: it reports, once, that the hold fires,
  // if the press is still on.
  Press.prototype.due = function () {
    if (!this.on || this.fired || this.swiping) return false;
    this.fired = true;
    return true;
  };

  // up is the finger lifting, at x and the event's own time at: 'hold'
  // when the hold fired, 'swipe' when it takes the row, 'back' when a
  // swipe doesn't (the click of each is swallowed, for CLICK_GUARD_MS),
  // else 'tap' (the row's own click goes on), or '' for a pointer this
  // press isn't following. row is what it is on.
  Press.prototype.up = function (id, t, x, at, row) {
    if (!this.on || id !== this.id) {
      if (this.apart) this.lift(id, t, !!this.swept && this.swept.id === id, row);
      this.heard(id);
      return '';
    }
    var how = this.fired ? 'hold' : 'tap';
    if (this.swiping) {
      this.track(x, at);
      how = letsGo(this.far, this.width, this.speed()) ? 'swipe' : 'back';
    }
    this.end();
    if (this.apart) this.lift(id, t, how !== 'tap', row);
    else if (how !== 'tap') this.lift('', t, true);
    this.heard(id);
    return how;
  };

  // heard: the pointer id's own lift has come, so its next one is of
  // nothing swept here: a mouse keeps its id, and a button this press
  // wouldn't follow has a lift with no down before it.
  Press.prototype.heard = function (id) {
    if (this.swept && this.swept.id === id) this.swept = null;
  };

  Press.prototype.lift = function (id, t, mine, row) {
    this.forget(id);
    this.lifts.push({ id: id, at: t, mine: mine, row: row });
    if (this.swept && this.swept.id === id) this.swept.due = false;
  };

  // lifted: every finger is off the page at t, whatever was heard of each.
  Press.prototype.lifted = function (t) {
    if (this.swept && this.swept.due) this.lift(this.swept.id, t, true, this.swept.row);
    this.lifts = this.lifts.filter(function (l) { return t - l.at <= CLICK_GUARD_MS; });
  };

  // forget: the pointer id's lift has no click to come; with none named,
  // no lift has (a touch cancelled, the page hidden).
  Press.prototype.forget = function (id) {
    this.lifts = this.lifts.filter(function (l) { return id !== undefined && l.id !== id; });
    if (id === undefined && this.swept) this.swept.due = false;
  };

  // other is another pointer going down anywhere on the page: it ends
  // the press as nothing, reported, unless the hold has fired.
  Press.prototype.other = function (id) {
    if (!this.on || this.fired || id === this.id) return false;
    this.end();
    return true;
  };

  // end ends the press as nothing: a cancel, a scroll, a second finger.
  Press.prototype.end = function () {
    if (this.swiping) this.swept = { id: this.id, row: this.row, due: true };
    this.swiping = false;
    this.on = false;
    this.id = null;
  };

  // swallow reports whether a click at t on row, by the pointer id, is the
  // lift of a hold or a swipe. It answers one lift, a tap's too, which is
  // then forgotten: one on its own row, the pointer's it names, or the last
  // there when it names none of them (WebKitGTK's all name the mouse's).
  Press.prototype.swallow = function (t, id, row) {
    var on = this.lifts.filter(function (l) { return l.row === row && t - l.at <= CLICK_GUARD_MS; });
    var l = on.filter(function (x) { return x.id === id; })[0] || on.pop();
    if (!l) return false;
    this.forget(l.id);
    return l.mine;
  };

  // Drag is one finger on a bottom sheet (docs/phone-native.md "A sheet
  // drags down"), from its down to its lift: as iOS's, a finger that goes
  // down takes the sheet with it, and letting go closes it or has it spring
  // back, by letsGo turned on its side (the sheet's height for the row's
  // width). The page keeps the touch (move says 'hold' or 'drag': the
  // caller prevents the scroll) unless the sheet's own content scrolls and
  // isn't at its top, or the finger's first move is up it: then it is the
  // browser's scroll, whole. A kept touch that leaves the slop any way but
  // down is nothing, to its end. Only the touch that went down is followed;
  // a second finger ends it. Times are ms, positions px.
  function Drag() {
    this.on = false;
    this.own = false;      // the page has the touch
    this.moved = false;    // it left the slop
    this.dragging = false; // ... downward: the sheet follows
    this.far = 0;          // how far down the sheet is
    this.height = 0;
    this.trail = [];
    this.id = null;
    this.x = 0;
    this.y = 0;
  }

  // down starts a drag of a sheet height px tall, whose content scrolls
  // or not, and is top px from its own top; a second finger while one is
  // down ends both.
  Drag.prototype.down = function (id, x, y, height, scrolls, top) {
    if (this.on) { this.end(); return false; }
    this.on = true;
    this.id = id;
    this.x = x;
    this.y = y;
    this.height = height;
    this.scrolls = !!scrolls;
    this.own = !(scrolls && top > 0);
    this.moved = false;
    this.dragging = false;
    this.far = 0;
    this.trail = [];
    return true;
  };

  // move says what the finger's move is: 'drag', the sheet at far; 'hold',
  // the page's and nothing moves; '' the browser's.
  Drag.prototype.move = function (id, x, y, at) {
    if (!this.on || id !== this.id || !this.own) return '';
    var dx = x - this.x, dy = y - this.y;
    if (!this.moved) {
      if (this.scrolls && dy < 0) { this.own = false; return ''; }
      if (dx * dx + dy * dy <= SLOP_PX * SLOP_PX) return 'hold';
      this.moved = true;
      this.dragging = dy > 0 && dy >= Math.abs(dx);
    }
    if (!this.dragging) return 'hold';
    this.track(y, at);
    return 'drag';
  };

  Drag.prototype.track = function (y, at) {
    this.far = Math.max(0, y - this.y);
    this.trail.push({ x: this.far, at: at });
    while (this.trail.length > 1 && at - this.trail[1].at >= FLICK_MS) this.trail.shift();
  };

  // up is the finger lifting at y and the event's time at: 'close' when
  // letting go takes the sheet, 'back' when it springs back, 'still' for a
  // kept touch that left the slop and dragged nothing (its click is
  // swallowed as theirs are), 'tap' for one that stayed in it (its click
  // goes on), '' for a touch this drag isn't keeping.
  Drag.prototype.up = function (id, y, at) {
    if (!this.on || id !== this.id) return '';
    var how = !this.own ? '' : this.dragging ? 'back' : this.moved ? 'still' : 'tap';
    if (this.dragging) {
      this.track(y, at);
      if (letsGo(-this.far, this.height, -speedOf(this.trail))) how = 'close';
    }
    this.end();
    return how;
  };

  // end ends the drag as nothing: a cancel, a second finger, the sheet
  // closed under it.
  Drag.prototype.end = function () {
    this.on = false;
    this.own = false;
    this.dragging = false;
    this.id = null;
  };

  // VERBS are the sheet's words for each write; LEVEL the attention item.
  // The last five aren't writes: the thread's ways to answer and the card's
  // Cancel (docs/phone-compose.md, sections 8 and 9).
  var VERBS = {
    archive: 'Archive', trash: 'Trash', spam: 'Spam', star: 'Star', unstar: 'Unstar',
    unread: 'Mark unread', read: 'Mark read', attention: 'Attention…',
    reply: 'Reply', 'reply-all': 'Reply All', forward: 'Forward', 'delete-draft': 'Delete Draft', 'save-draft': 'Save Draft',
  };

  // ICONS: each write's icon in the set, and the other controls' (the
  // card's paperclip and Send, the lists' compose button, Reply);
  // LEVEL_ICONS a level's, its list's (Inbox's tray for today, Noise's
  // struck bell for never).
  var ICONS = {
    archive: 'archive', trash: 'trash', spam: 'spam', star: 'starred', unstar: 'starred',
    unread: 'unread', read: 'read', more: 'more', reply: 'reply', 'reply-all': 'reply-all', forward: 'forward',
    attach: 'attach', compose: 'compose', send: 'send',
  };
  var LEVEL_ICONS = { now: 'now', today: 'inbox', later: 'later', never: 'noise' };

  function levelIcon(level) {
    return typeof level === 'string' && own.call(LEVEL_ICONS, level) ? LEVEL_ICONS[level] : '';
  }

  function item(id, ico) {
    return { id: id, label: VERBS[id], ico: ico || (own.call(ICONS, id) ? ICONS[id] : '') };
  }

  // rowActions is what a row's sheet offers, in order: st is the row as
  // drawn ({flagged, unread, attn: its level while its account sorts it,
  // whose icon Attention… shows}), view the list's data-view. A write
  // the phone's page would refuse from this view (tri.skip: trash in
  // Trash, spam in Spam, either from the other) isn't offered, and
  // neither is archive where nothing is in the inbox (Trash, Spam): an
  // item is always something that happens.
  function rowActions(st, view) {
    st = st || {};
    var out = [];
    if (view !== 'trash' && view !== 'spam') out.push(item('archive'));
    if (!tri.skip('trash', view, true)) out.push(item('trash'));
    out.push(item(st.flagged ? 'unstar' : 'star'));
    out.push(item(st.unread ? 'read' : 'unread'));
    if (!tri.skip('spam', view, true)) out.push(item('spam'));
    if (st.attn) out.push(item('attention', levelIcon(st.attn)));
    return out;
  }

  // threadMore is the thread's More sheet (docs/phone-native.md "The
  // strip, for the thumb"): everything the thread's four don't hold, in
  // order. inView is the thread's data-in (the list it was opened from);
  // st the thread as drawn when the sheet opens ({flagged, attn: its
  // level while its account sorts it, whose icon Attention… shows}).
  // Spam only where the phone's page would send it, as rowActions.
  // st.reply is the strip's Reply for the message it answers ('reply' or
  // 'reply-all', '' with none): first here are the ways to answer it that
  // the strip isn't showing.
  function threadMore(inView, st) {
    st = st || {};
    var out = [];
    if (st.reply === 'reply-all') out.push(item('reply'));
    if (st.reply) out.push(item('forward'));
    out.push(item(st.flagged ? 'unstar' : 'star'), item('unread'));
    if (!tri.skip('spam', inView, true)) out.push(item('spam'));
    if (st.attn) out.push(item('attention', levelIcon(st.attn)));
    return out;
  }

  // usual is which of the strip's Archive and Trash carries the mark:
  // word is the server's (data-usual: what this mail usually gets),
  // anything but its two words none; a starred thread is one he keeps,
  // so Archive whatever the server said.
  function usual(word, flagged) {
    if (word !== 'archive' && word !== 'trash') return '';
    return flagged ? 'archive' : word;
  }

  // swipeAct is what a swipe left does to a row (docs/phone-native.md "The
  // swipe, by the mail"): Trash where this mail usually gets it, by the
  // strip's own rule (usual, of the server's word and the row's star), on
  // a list whose sheet offers Trash; Archive anywhere else, which loses
  // nothing.
  function swipeAct(word, flagged, view) {
    return usual(word, flagged) === 'trash' && !tri.skip('trash', view, true) ? 'trash' : 'archive';
  }

  // swipeRight is what a swipe right does to a row of view, '' for nothing:
  // one step further out, in the views' own order (the same doc, "Right is
  // one step out"). Inbox's goes to Later and Later's to Noise, this thread
  // alone and never its sender (MOVES: the attention level each is), where
  // the row is sorted (attn, its level); Noise's is its sheet's Spam.
  var MOVES = { later: 'later', noise: 'never' };
  function swipeRight(view, attn) {
    if (view === 'noise') return tri.skip('spam', view, true) ? '' : 'spam';
    if (!attn) return '';
    return view === 'inbox' ? 'later' : view === 'later' ? 'noise' : '';
  }

  // replyVerb is the strip's one Reply: Reply All, his default, where it
  // would reach anyone Reply wouldn't (all, the server's word), else Reply.
  function replyVerb(all) { return all ? 'reply-all' : 'reply'; }

  // draftItems is the card's Cancel sheet, as iOS Mail's: Delete Draft
  // (the desk's Discard), then Save Draft; the sheet's own Cancel closes
  // it. Words alone, no icon.
  function draftItems() {
    return [{ id: 'delete-draft', label: VERBS['delete-draft'], ico: '' }, { id: 'save-draft', label: VERBS['save-draft'], ico: '' }];
  }

  // doneText is the toast after a write: what was done, and to what.
  function doneText(label, subject) {
    var s = typeof subject === 'string' ? subject.trim() : '';
    return s ? label + ': ' + s : label;
  }

  // ---- page transitions (docs/phone-native.md "Page transitions") --------
  // The page being revealed types its view transition from two records
  // in sessionStorage, each read as data: FROM_KEY, the handoff a list's
  // tap or an archive's advance leaves for the thread it opens (app.js
  // openRow, nextThread; claimOpened takes it), and POP_KEY, {at, list},
  // which a thread opened from a list writes as it hides (app.js). A
  // list's tap on another view leaves that key its note too (viewNote),
  // which start takes as the page it names is parsed.
  var FROM_KEY = 'pneu:from';
  var POP_KEY = 'pneu:pop';
  var POP_MS = 5000;
  // SHELL_KEY is there once this tab has shown the local inbox's shell
  // (shell-act.js): the app's way back with no list to name is then the
  // shell (app.js storedView).
  var SHELL_KEY = 'pneu:shell';

  function record(json) {
    var v = null;
    try { v = JSON.parse(json); } catch (e) { return null; }
    return v && typeof v === 'object' && !Array.isArray(v) ? v : null;
  }

  function fresh(at, now, ms) {
    if (typeof at !== 'number' || typeof now !== 'number') return false;
    var age = now - at;
    return age >= 0 && age < ms;
  }

  function aList(v) { return tri.fromURL(v) !== null; }

  // cardPath is whether path is compose's card's (docs/phone-compose.md,
  // section 8): a new message, a reply or a forward, as app.js and
  // the shell open them.
  function cardPath(path) {
    return typeof path === 'string' && (path === '/compose' || /^\/(?:reply|forward)\/[^/?#]+\/[^/?#]+$/.test(path));
  }

  // fallTo is the place a record says the card left for, when it is a
  // list, the shell or a thread: what a fall may land on.
  function fallTo(v) {
    return typeof v === 'string' && (aList(v) || tri.threadPath(v) === v);
  }

  // viewNote is what a list leaves in FROM_KEY for the list at to, which
  // a tap on it is opening (a view, the way home, a search): {at, view},
  // view as the address bar will spell it, so the page it names finds
  // itself in it; '' when to is no list. The same shape tells a note from
  // a thread's handoff and a card's (viewOf).
  var NOTE_BASE = 'https://pneu.invalid';
  function viewNote(to, now) {
    if (!aList(to) || typeof now !== 'number') return '';
    var view = to;
    if (to !== tri.SHELL_PATH) {
      try {
        var u = new URL(to, NOTE_BASE);
        view = u.pathname + u.search;
      } catch (e) { return ''; }
    }
    return aList(view) ? JSON.stringify({ at: now, view: view }) : '';
  }

  // viewOf is the list a note names, or null: json isn't a view's note.
  function viewOf(json) {
    var f = record(json);
    return f && typeof f.view === 'string' && aList(f.view) ? f.view : null;
  }

  // HEADS is every list's heading, and the icon its empty page's mark is
  // ('' for pneu's own): list.html's, and what a note may say of the page
  // left. Fixed words alone, so nothing of mail is ever in one.
  var HEADS = { Inbox: '', Later: 'later', Noise: 'noise', Starred: '', Sent: '', All: '', Spam: '', Trash: '', Search: '' };

  // noteFrom is a view's note (json) with what the page left shows as it
  // goes: from, its heading, and bare, that its list is empty. '' for a
  // heading that isn't a list's, or a json that is no note.
  function noteFrom(json, from, bare) {
    if (viewOf(json) === null || !own.call(HEADS, from)) return '';
    var f = record(json);
    return JSON.stringify({ at: f.at, view: f.view, from: from, bare: bare === true });
  }

  // cameFrom reads that back, {from, bare}, or null.
  function cameFrom(json) {
    var f = viewOf(json) === null ? null : record(json);
    return f && typeof f.from === 'string' && own.call(HEADS, f.from) ? { from: f.from, bare: f.bare === true } : null;
  }

  // revealType is the transition for the page at path (location.pathname)
  // and search (location.search) as it is revealed at now: 'push' for a
  // thread the handoff names, left within tri.FROM_MS; 'pop' for the list
  // a thread that hid within POP_MS was opened from, when the reveal came
  // by a traversal (traversed: Back or the edge, not a list opened anew);
  // '' for anything else, which has none. The card (docs/phone-compose.md,
  // section 8) has a type of its own each way: 'rise' for a card the
  // handoff names ({at, card}, left by the tap that opened it, within
  // tri.FROM_MS), 'fall' for the page a card left for within POP_MS, by
  // Cancel or Send, whichever way it went ({at, fall} in the pop record).
  // And 'switch' for a list a tap on another list opened (viewNote, left
  // within tri.FROM_MS), never by a traversal: the views are peers, so
  // one fades in where the other was and nothing slides.
  function revealType(path, search, fromJSON, popJSON, now, traversed) {
    if (typeof path !== 'string') return '';
    var here = path + (typeof search === 'string' ? search : '');
    var f = record(fromJSON), p = record(popJSON);
    if (cardPath(path)) return f && f.card === here && fresh(f.at, now, tri.FROM_MS) ? 'rise' : '';
    if (p && fallTo(p.fall) && p.fall === here && fresh(p.at, now, POP_MS)) return 'fall';
    if (tri.threadPath(path)) {
      return f && f.thread === path && aList(f.list) && fresh(f.at, now, tri.FROM_MS) ? 'push' : '';
    }
    if (traversed === true) return p && aList(p.list) && p.list === here && fresh(p.at, now, POP_MS) ? 'pop' : '';
    return aList(here) && viewOf(fromJSON) === here && fresh(f.at, now, tri.FROM_MS) ? 'switch' : '';
  }

  // traversal is whether a reveal came by going back or forward in
  // history: a document's first reveal by its navigation's type (an
  // engine that doesn't say is no), a later one (a restore from the
  // back-forward cache) always.
  function traversal(first, navType) {
    return !first || navType === 'back_forward';
  }

  // pageDy is how far the old main sat below the new one, in px, read off
  // the page group's keyframes, ty each one's transform's vertical
  // translation: NaN when the engine doesn't say (fewer than two frames,
  // or an end without a transform), which the caller takes as can't
  // tell, never as nothing.
  function pageDy(frames, ty) {
    if (!Array.isArray(frames) || frames.length < 2) return NaN;
    var a = frames[0] && frames[0].transform, b = frames[frames.length - 1] && frames[frames.length - 1].transform;
    if (typeof a !== 'string' || typeof b !== 'string' || !a || !b) return NaN;
    var dy = ty(a) - ty(b);
    return isFinite(dy) ? dy : NaN;
  }

  // clearBadge takes the app icon's badge off: the app is in front. A
  // hint, so a browser without it, or that refuses, is no error.
  function clearBadge(nav) {
    if (nav && typeof nav.clearAppBadge === 'function') nav.clearAppBadge().catch(function () { /* a hint */ });
  }

  // laterWords is what the phone says of Later's count c ({n, more, unread}, from
  // the status or the shell's snapshot; null for none), docs/inbox.md, 6
  // "The phone": the capsule's number (cap, 999+ past 999, N+ with more),
  // the views sheet's (full, uncapped) and the capsule's half's name
  // (label); cap and full are '' while Later holds nothing, more counting
  // as something. unread, that some of it is unread, is the accent on
  // both (data-unread), and tail what ends their names for it.
  // With thousands separators, as the tube's; base.html phone-piles
  // and phone-station render the same.
  var LATER_CAP = 999;
  function laterWords(c) {
    if (!c || !(c.n > 0 || c.more)) return { cap: '', full: '', label: 'Later', unread: false, tail: '' };
    var full = tri.count(c.n) + (c.more ? '+' : ''), one = c.n === 1 && !c.more, unread = c.n > 0 && c.unread === true;
    var tail = unread ? (one ? ', unread' : ', some unread') : '';
    return { cap: c.n > LATER_CAP ? LATER_CAP + '+' : full, full: full, unread: unread, tail: tail,
      label: 'Later, ' + full + (one ? ' thread' : ' threads') + tail };
  }

  // ---- the pull (docs/phone-local.md "Pull (3c)") -------------------------

  // A pull: how far past its top the page is for a Sync, how long after
  // its last scroll it is at rest, and the most it has to come back in
  // once the finger is up.
  var PULL_PX = 72, REST_MS = 100, BOUNCE_MS = 1000;
  // One retrace of the mark while a Sync is out, and how long its end
  // shows (phone-sheets.css mark-retrace and mark-fade).
  var LOOP_MS = 1500, ENDING_MS = 800;
  // How far the page has scrolled when the small title takes over.
  var TITLE_PX = 40;

  // whole is when a retrace begun at at is next whole, one cycle at least.
  function whole(at, now) { return at + Math.max(1, Math.ceil((now - at) / LOOP_MS)) * LOOP_MS; }

  // pastTitle: the large title has scrolled away, the page at y, page tall on
  // a screen screen tall. Only what the page can scroll counts: WebKit's
  // bounce takes scrollY past the end, and on a page shorter than the
  // screen that would show the small title over the large one until the
  // page settles.
  function pastTitle(y, page, screen) { return Math.min(y, page - screen) > TITLE_PX; }

  // Pull is the finger that pulls the page down past its top, where the
  // engine lets it (WebKit: scrollY is then negative; an engine that never
  // says so has no pull): one that came down alone, with the page at its
  // top and at rest, so not one laid on a bounce. far is how far past it
  // has the page, until the page is back; back, that it is on its way
  // there with the finger up. Times are ms, distances px.
  function Pull() {
    this.on = false;
    this.back = false;
    this.far = 0;
    this.crossed = false;
    this.moved = -Infinity; // when the page last scrolled
  }
  // down is a touch that starts, n fingers down with it, the page at y;
  // free, that a pull may begin.
  Pull.prototype.down = function (n, y, at, free) {
    this.end();
    this.on = free && n === 1 && y === 0 && at - this.moved >= REST_MS;
  };
  // scroll is the page come to y, look the page found there: true once in
  // a gesture, as it crosses PULL_PX.
  Pull.prototype.scroll = function (y, at) {
    this.moved = at;
    return this.look(y);
  };
  Pull.prototype.look = function (y) {
    if (!this.on && !this.back) return false;
    this.far = Math.max(0, -y);
    if (this.far === 0) this.back = false;
    if (!this.on || this.crossed || this.far < PULL_PX) return false;
    this.crossed = true;
    return true;
  };
  Pull.prototype.up = function () {
    this.back = this.on && this.far > 0;
    this.on = false;
  };
  Pull.prototype.end = function () {
    this.on = this.back = this.crossed = false;
    this.far = 0;
  };

  // ---- the empty mark's dial (docs/phone-native.md "The empty mark turns") --

  // DIAL is the lists it turns between, in the views' order: each its view
  // and its name.
  var DIAL = [['inbox', 'Inbox'], ['later', 'Later'], ['noise', 'Noise']];
  function dialOf(view) {
    for (var i = 0; i < DIAL.length; i++) if (DIAL[i][0] === view) return i;
    return -1;
  }

  // A Dial is the mark's angle, in degrees clockwise from upright, with a
  // groove at every third (DIAL_STEP), one for each list. Held, the mark is
  // on the finger by a stiff band, and felt is where the finger has it: the
  // groove holds it back on the way out and hurries it on past half way.
  // Let go, a rubber band to the nearest groove has it, hardest from
  // between two: it goes a little past and comes back to rest. Fast
  // (DIAL_FLING, degrees a second), it has little drag and runs over them.
  // Angles are the finger's about the mark's middle, null too near it to
  // mean one; step moves it a frame, at ms, in steps of DIAL_TICK s.
  var DIAL_STEP = 120, DIAL_HOLD = 0.86, DIAL_BAND = 62, DIAL_PULL = 24, DIAL_DAMP = 0.48;
  var DIAL_FLING = 1000, DIAL_DRAG = 4, DIAL_MOST = 2600, DIAL_TICK = 1 / 480;
  function Dial() {
    this.angle = 0;
    this.speed = 0;
    this.finger = 0; // how far round the finger has it
    this.held = false;
    this.last = null;
    this.free = false; // let go, and not yet at rest
    this.to = null; // the groove a cancel has it go to
    this.at = null;
  }
  // near is the turn from b to a, the short way.
  function near(a, b) { return ((a - b) % 360 + 540) % 360 - 180; }
  function groove(a) { return Math.round(a / DIAL_STEP) * DIAL_STEP; }
  function felt(f) { return f - DIAL_HOLD * DIAL_STEP / (2 * Math.PI) * Math.sin(2 * Math.PI * f / DIAL_STEP); }
  function unfelt(a) {
    for (var lo = a - 60, hi = a + 60, i = 0; i < 30; i++) {
      var m = (lo + hi) / 2;
      if (felt(m) < a) lo = m;
      else hi = m;
    }
    return (lo + hi) / 2;
  }
  // down takes it where it is, one still running included.
  Dial.prototype.down = function (a) {
    if (!this.on()) this.at = null;
    this.held = true;
    this.free = false;
    this.to = null;
    this.finger = unfelt(this.angle);
    this.last = a;
  };
  Dial.prototype.move = function (a) {
    if (!this.held) return;
    if (a !== null && this.last !== null) this.finger += near(a, this.last);
    this.last = a;
  };
  // up lets it go at the speed it has; cancel, to upright.
  Dial.prototype.up = function () {
    if (!this.held) return;
    this.held = false;
    this.free = true;
    this.speed = Math.max(-DIAL_MOST, Math.min(DIAL_MOST, this.speed));
  };
  Dial.prototype.cancel = function () {
    this.held = false;
    this.free = true;
    this.speed = 0;
    this.to = Math.round(this.angle / 360) * 360;
  };
  // rest is it in its groove at once.
  Dial.prototype.rest = function () {
    this.angle = this.to === null ? groove(this.angle) : this.to;
    this.speed = 0;
    this.held = this.free = false;
    this.to = this.at = null;
  };
  // step is a frame at at: true once, as it comes to rest. A frame late by
  // more than 50ms counts as that.
  Dial.prototype.step = function (at) {
    if (!this.on()) return false;
    var t = this.at === null ? 0 : Math.min(0.05, Math.max(0, at - this.at) / 1000);
    this.at = at;
    for (; t > 0; t -= DIAL_TICK) {
      var dt = Math.min(t, DIAL_TICK), off, k, drag;
      if (this.held) {
        off = this.angle - felt(this.finger);
        k = DIAL_BAND;
        drag = 2 * k;
      } else {
        off = this.angle - (this.to === null ? groove(this.angle) : this.to);
        k = DIAL_PULL;
        drag = this.to === null && Math.abs(this.speed) > DIAL_FLING ? DIAL_DRAG : 2 * DIAL_DAMP * k;
      }
      this.speed += (-k * k * off - drag * this.speed) * dt;
      this.angle += this.speed * dt;
      if (this.free && Math.abs(off) < 0.7 && Math.abs(this.speed) < 22) {
        this.rest();
        return true;
      }
    }
    return false;
  };
  Dial.prototype.on = function () { return this.held || this.free; };
  // by is how many lists on it stands, 0 for this one.
  Dial.prototype.by = function () { return (Math.round(this.angle / DIAL_STEP) % 3 + 3) % 3; };

  // ---- one mark's lines into another's, turned ------------------------------
  // A line is an array of points, [x, y] about the middle it turns about.
  function spin(l, deg) {
    var a = deg * Math.PI / 180, c = Math.cos(a), s = Math.sin(a);
    return l.map(function (p) { return [p[0] * c - p[1] * s, p[0] * s + p[1] * c]; });
  }
  function area(l) {
    return l.reduce(function (sum, p, i) {
      var q = l[(i + 1) % l.length];
      return sum + p[0] * q[1] - q[0] * p[1];
    }, 0) / 2;
  }
  // fit is b's points in the order that takes them least far from a's: a
  // closed line may begin anywhere, and an outline goes round the way a
  // does, or it would turn inside out on the way.
  function fit(a, b) {
    var n = b.length, closed = Math.abs(b[0][0] - b[n - 1][0]) + Math.abs(b[0][1] - b[n - 1][1]) < 0.3;
    var back = b.slice().reverse(), ways = [b, back], best = b, least = Infinity;
    if (Math.abs(area(a)) > 25 && Math.abs(area(b)) > 25) ways = [area(a) * area(b) > 0 ? b : back];
    ways.forEach(function (w) {
      for (var k = 0; k < (closed ? n - 1 : 1); k++) {
        var sum = 0;
        for (var i = 0; i < n; i++) {
          var p = closed ? w[(i + k) % (n - 1)] : w[i];
          sum += (a[i][0] - p[0]) * (a[i][0] - p[0]) + (a[i][1] - p[1]) * (a[i][1] - p[1]);
        }
        if (sum >= least) continue;
        least = sum;
        best = closed ? w.map(function (_, j) { return w[(j + k) % (n - 1)]; }) : w;
      }
    });
    return best;
  }
  // DIAL_MATES is which line of one mark is which of another's, by DIAL's
  // places and the order they are drawn in: outline to outline, the bowl to
  // the hands or the clapper, the hands to the stroke through the bell. A
  // line with none (null) grows out of its own middle.
  var DIAL_MATES = { '01': [[0, 0], [1, 1]], '02': [[0, 0], [1, 1], [null, 2]], '12': [[0, 0], [1, 2], [null, 1]] };
  // mates pairs the lines of the mark at i in marks (as DIAL has them) with
  // those of the next one round (way 1) or the one before (-1), which lie
  // turned back, so they are upright once the mark has gone that third.
  function mates(marks, i, way) {
    var j = (i + way + 3) % 3, turn = -DIAL_STEP * way;
    if (i > j) return mates(marks, j, -way).map(function (p) { return [spin(p[1], turn), spin(p[0], turn)]; });
    return DIAL_MATES['' + i + j].map(function (m) {
      var b = spin(marks[j][m[1]], turn);
      if (m[0] !== null) return [marks[i][m[0]], fit(marks[i][m[0]], b)];
      return [b.map(function () { return b[b.length >> 1]; }), b];
    });
  }
  // bent is how a mark turned to angle is drawn: the groove it is drawn
  // from (at, in thirds), the way to the one it is bending into, and how
  // far it has: none near a groove, and nearly all of it about half way.
  function bent(angle) {
    var n = Math.floor(angle / DIAL_STEP), p = angle / DIAL_STEP - n, on = p <= 0.5;
    var x = Math.max(0, ((on ? p : 1 - p) - 0.22) / 0.56);
    return { at: on ? n : n + 1, way: on ? 1 : -1, far: 4 * x * x * x };
  }

  // nudging answers a return to the app with the top edge in another
  // ground for NUDGE_MS, then the page's own again (app.css and shell.css,
  // the root's data-edge). iOS's blur over the top came back on a Home
  // Screen app brought to the front, though the page's edge was what it
  // was at launch (docs/phone.md "The status bar and the safe areas"): the
  // blur is hidden while WebKit's colour strip over the status bar shows,
  // and a strip taken away and put back inside its own 100ms fade never
  // says it is back. An edge of another colour is what a page can send
  // that has WebKit decide again, so a return sends two: one at once, and
  // one after whatever the return was still doing. io: set(on) marks the
  // root or clears it, later(f, ms) and cancel(handle) are the timer. A
  // return inside another's NUDGE_MS keeps the mark for a whole one more.
  var NUDGE_MS = 600;
  function nudging(io) {
    var due = null;
    return function () {
      if (due !== null) io.cancel(due);
      io.set(true);
      due = io.later(function () {
        due = null;
        io.set(false);
      }, NUDGE_MS);
    };
  }

  var T = {
    HOLD_MS: HOLD_MS, SLOP_PX: SLOP_PX, CLICK_GUARD_MS: CLICK_GUARD_MS, LIFT_MS: LIFT_MS, EDGE_PX: EDGE_PX, Press: Press, swipes: swipes, letsGo: letsGo, Drag: Drag,
    VERBS: VERBS, ICONS: ICONS, rowActions: rowActions, threadMore: threadMore, usual: usual, swipeAct: swipeAct, swipeRight: swipeRight, MOVES: MOVES, levelIcon: levelIcon, replyVerb: replyVerb, draftItems: draftItems, cardPath: cardPath,
    doneText: doneText, FROM_KEY: FROM_KEY, POP_KEY: POP_KEY, POP_MS: POP_MS, SHELL_KEY: SHELL_KEY, revealType: revealType, viewNote: viewNote, viewOf: viewOf, HEADS: HEADS, noteFrom: noteFrom, cameFrom: cameFrom,
    traversal: traversal, pageDy: pageDy, laterWords: laterWords, clearBadge: clearBadge,
    Pull: Pull, PULL_PX: PULL_PX, LOOP_MS: LOOP_MS, ENDING_MS: ENDING_MS, whole: whole, pastTitle: pastTitle,
    nudging: nudging, NUDGE_MS: NUDGE_MS, DIAL: DIAL, dialOf: dialOf, Dial: Dial, mates: mates, bent: bent,
  };
  if (typeof module === 'object' && module.exports) {
    module.exports = T;
    return;
  }
  var Pneu = (root.Pneu = root.Pneu || {});
  Pneu.touch = T;

  // The top edge's nudge, on every phone page and the shell (start).
  var nudge = nudging({
    set: function (on) {
      if (on) document.documentElement.setAttribute('data-edge', '');
      else document.documentElement.removeAttribute('data-edge');
    },
    later: function (f, ms) { return setTimeout(f, ms); },
    cancel: function (h) { clearTimeout(h); },
  });

  // The page's view transition, typed before its first frame: this script
  // is in <head>, where pagereveal can't be missed (a deferred one can run
  // after it). tube.js stands aside on the phone. A transition with no
  // type is skipped; an engine without types, or without view
  // transitions, shows none. The handoff is read here, as the page is
  // parsed: app.js is deferred, and may run, and claimOpened take it,
  // before the first reveal. A later reveal (a restore from the
  // back-forward cache) reads the tab as it is then.
  // With painted (the shell's), a pop or a fall is shown only while it
  // says the list is on the page: one with no rows yet would slide in
  // empty, or show empty under the card. A switch needs no such word: its
  // fade waits for the rows (app.css, the root's data-loading).
  // A view's note is for this document alone, so it leaves the tab as it
  // is read: a reload, or the page brought back, finds none.
  var landed = null, first = true, started = false, painted = null;
  function start(listed) {
    if (started) return;
    started = true;
    painted = listed || null;
    try {
      landed = root.sessionStorage.getItem(FROM_KEY);
      if (tri && viewOf(landed) !== null) root.sessionStorage.removeItem(FROM_KEY);
    } catch (err) { /* no storage: no type */ }
    root.addEventListener('pageswap', swap);
    root.addEventListener('pagereveal', reveal);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'visible') nudge();
    });
  }
  function reveal(e) {
    settle(); // a page brought back whole may have left mid-change
    var from = null, pop = null;
    try {
      var s = root.sessionStorage;
      from = first ? landed : s.getItem(FROM_KEY);
      pop = s.getItem(POP_KEY);
      s.removeItem(POP_KEY);
    } catch (err) { /* no storage: no type */ }
    var back = traversal(first, navType());
    first = false;
    landed = null;
    var vt = e.viewTransition;
    if (!vt) return;
    var type = tri ? revealType(location.pathname, location.search, from, pop, Date.now(), back) : '';
    if ((type === 'pop' || type === 'fall') && painted && !painted()) type = '';
    if (type && vt.types && typeof vt.types.add === 'function' && vt.ready && typeof vt.ready.then === 'function') {
      vt.types.add(type);
      if (type === 'switch') turn(cameFrom(from));
      vt.ready.then(function () { level(vt); }, function () { /* skipped */ });
      return;
    }
    skip(vt);
  }

  // ---- the heading and the mark, one view into another ---------------------
  // docs/phone-native.md "The heading and the mark". As a list leaves for
  // another (swap), its heading and an empty list's mark become parts of
  // their own (the root's data-switch, app.css), and its note says what
  // they were. The page that comes (turn) lays the old letters over its
  // own heading and the old mark over its own, as they stood, before its
  // first frame; once its rows are drawn (data-loading) the letters roll
  // (phone-sheets.css) and the mark's lines bend into its own, or fade
  // where the list isn't empty. All of it comes off at the end (settle):
  // what is left is the page as it was served. A page left by its dial
  // (dialing) already shows this one's heading and mark (spun): neither
  // changes again, and the mark goes only where there are rows.
  var SVG = 'http://www.w3.org/2000/svg';
  var TURN_MS = 620; // the last of the longest heading's letters is in
  var MORPH_MS = 520;
  var POINTS = 96;
  var turning = null;
  var spun = ''; // the heading of the list this page's dial leaves for

  function heading() { return document.querySelector('#head > h1, #list > h1'); }
  function bareMark() { return document.querySelector('.empty-mark:not(#moving)'); }
  function drawn(e) { return !!e && root.getComputedStyle(e).display !== 'none'; }

  function swap(e) {
    settle();
    if (!e.viewTransition) return;
    try {
      var s = root.sessionStorage, h = heading();
      // Scrolled, the heading isn't all there to be left.
      if (!drawn(h) || root.scrollY > 0) return;
      var bare = drawn(bareMark()), note = noteFrom(s.getItem(FROM_KEY), spun || h.textContent, bare);
      if (!note) return;
      s.setItem(FROM_KEY, note);
      document.documentElement.setAttribute('data-switch', bare && !spun ? 'mark' : 'title'); // the dial's is #moving
    } catch (err) { /* no storage: it fades with its page */ }
  }

  // letters is a word's own, each in a span, for one side of the roll.
  function letters(cls, word) {
    var w = el('span', cls);
    word.split('').forEach(function (c) { w.appendChild(el('span', '', c)); });
    return w;
  }
  // rolling lays from's letters and to's over heading h, to roll.
  function rolling(h, from, to) {
    var r = el('span', 'roll');
    r.setAttribute('aria-hidden', 'true');
    r.appendChild(letters('out', from));
    r.appendChild(letters('in', to));
    return h.appendChild(r);
  }

  function turn(was) {
    var h = heading(), html = document.documentElement;
    if (!was || !drawn(h) || !own.call(HEADS, h.textContent)) return;
    var to = h.textContent, same = to === was.from, t = { roll: null, mark: null, lines: [], pairs: null, at: null, frame: 0 };
    if (same && !was.bare) return;
    turning = t;
    if (!same) t.roll = rolling(h, was.from, to);
    try {
      if (was.bare) lay(t, HEADS[was.from], HEADS[to]);
    } catch (err) {
      // An engine that can't measure a path: the marks change with no bend.
      if (t.mark) t.mark.remove();
      t.mark = null;
    }
    html.setAttribute('data-switch', 'in');
    t.frame = root.requestAnimationFrame(function step(now) {
      if (turning !== t) return;
      t.frame = root.requestAnimationFrame(step);
      if (html.hasAttribute('data-loading')) return;
      if (t.at === null) {
        t.at = now;
        if (t.mark && !drawn(bareMark())) t.mark.setAttribute('data-out', '');
        else if (same) return settle();
      }
      if (t.mark && !t.mark.hasAttribute('data-out')) bend(t, Math.min(1, (now - t.at) / MORPH_MS));
      if (now - t.at >= TURN_MS) settle();
    });
  }

  // lay puts a mark's lines, from's, over the page's own.
  function lay(t, from, to) {
    var main = document.querySelector('main'), a = lines(from), b = lines(to);
    if (!main || !a.length || !b.length) return;
    t.mark = document.createElementNS(SVG, 'svg');
    t.mark.setAttribute('id', 'moving');
    t.mark.setAttribute('class', 'empty-mark');
    t.mark.setAttribute('viewBox', '0 0 15 15');
    t.mark.setAttribute('aria-hidden', 'true');
    t.pairs = [];
    for (var i = 0; i < Math.max(a.length, b.length); i++) {
      t.pairs.push([a[Math.min(i, a.length - 1)], b[Math.min(i, b.length - 1)]]);
      t.lines.push(t.mark.appendChild(document.createElementNS(SVG, 'path')));
    }
    bend(t, 0);
    main.appendChild(t.mark);
  }

  // lines is a mark's, each as POINTS points along it in the mark's own 15
  // by 15: pneu's own off the navigation row's, or the icon called name
  // off the page's set, so neither is drawn a second time.
  function lines(name) {
    var svg = name ? icon(name) : document.querySelector('#nav-mark .mark');
    if (!svg) return [];
    var k = name ? 15 / 14 : 1, probe = document.createElementNS(SVG, 'path');
    return Array.prototype.map.call(svg.querySelectorAll('path, circle'), function (e) {
      probe.setAttribute('d', e.getAttribute('d') || round(+e.getAttribute('cx'), +e.getAttribute('cy'), +e.getAttribute('r')));
      var all = probe.getTotalLength(), out = [];
      for (var i = 0; i < POINTS; i++) {
        var p = probe.getPointAtLength(all * i / (POINTS - 1));
        out.push([p.x * k, p.y * k]);
      }
      return out;
    });
  }

  // round is a circle as a path, begun at its lower left as the marks'
  // outer lines are, so that none turns as it bends.
  function round(x, y, r) {
    var d = r * Math.SQRT1_2, arc = 'A' + r + ' ' + r + ' 0 0 1 ';
    return 'M' + (x - d) + ' ' + (y + d) + arc + (x + d) + ' ' + (y - d) + arc + (x - d) + ' ' + (y + d);
  }

  // between is the path of a line far of the way from a to b.
  function between(a, b, far) {
    return 'M' + a.map(function (s, j) {
      return (s[0] + (b[j][0] - s[0]) * far).toFixed(3) + ' ' + (s[1] + (b[j][1] - s[1]) * far).toFixed(3);
    }).join('L');
  }
  function bend(t, p) {
    var q = p < 0.5 ? 4 * p * p * p : 1 - Math.pow(2 - 2 * p, 3) / 2;
    t.lines.forEach(function (line, i) { line.setAttribute('d', between(t.pairs[i][0], t.pairs[i][1], q)); });
  }

  // settle ends a change where it stands and takes off all it put on.
  function settle() {
    var t = turning;
    turning = null;
    document.documentElement.removeAttribute('data-switch');
    if (!t) return;
    root.cancelAnimationFrame(t.frame);
    if (t.roll) t.roll.remove();
    if (t.mark) t.mark.remove();
  }

  // traversed is whether this document was come to by going back or
  // forward.
  function traversed() { return traversal(true, navType()); }

  // navType is this document's navigation's type, or '' where the engine
  // doesn't say.
  function navType() {
    try {
      var n = root.performance.getEntriesByType('navigation')[0];
      return n && typeof n.type === 'string' ? n.type : '';
    } catch (err) { return ''; }
  }

  function skip(vt) {
    if (typeof vt.skipTransition === 'function') vt.skipTransition();
  }

  // level keeps the slide level. The browser moves main's group from
  // where the old main was to where the new one is, and a list scrolled
  // down has its main far above the viewport's top: the slide would
  // sweep down the page with it. So the group is held where the new main
  // is, and the old image put back where it was by the distance between
  // the two (--page-dy, app.css), read off the group's own keyframes
  // (pageDy). An engine that doesn't say them cuts instead, where it can
  // skip; the group is cancelled only on a distance read.
  var GROUP = '::view-transition-group(page)';
  function level(vt) {
    var html = document.documentElement;
    var dy = NaN, g = null;
    try {
      g = document.getAnimations().filter(function (a) { return a.effect && a.effect.pseudoElement === GROUP; })[0] || null;
      if (g) dy = pageDy(g.effect.getKeyframes(), ty);
    } catch (err) { dy = NaN; }
    if (!g || !isFinite(dy)) { skip(vt); return; }
    g.cancel();
    html.style.setProperty('--page-dy', dy + 'px');
    var done = function () { html.style.removeProperty('--page-dy'); };
    vt.finished.then(done, done);
  }

  // ty is a transform's vertical translation in px ('none' is none), NaN
  // for one the engine can't parse.
  function ty(t) {
    if (t === 'none') return 0;
    try { return new DOMMatrixReadOnly(t).m42; } catch (err) { return NaN; }
  }

  // ---- the page ------------------------------------------------------------

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // icon is a copy of the set's icon called name, or null.
  function icon(name) {
    var set = document.getElementById('icons');
    if (!set || !set.content) return null;
    var found = null;
    Array.prototype.some.call(set.content.children, function (s) {
      if (s.getAttribute('data-ico') === name) found = s;
      return !!found;
    });
    return found ? found.cloneNode(true) : null;
  }

  // setIcon makes e's leading icon the set's name, or takes it away for
  // ''; one already showing it is left alone.
  function setIcon(e, name) {
    var had = e.firstElementChild && e.firstElementChild.matches('svg.ico') ? e.firstElementChild : null;
    if (had && had.getAttribute('data-ico') === name) return;
    var now = name ? icon(name) : null;
    if (had) had.remove();
    if (now) e.insertBefore(now, e.firstChild);
  }

  // hold makes every sel inside box a press-and-hold target: onHold(el)
  // when a still finger has held it for HOLD_MS. The element gets
  // .pressing while the finger is down (the row's feedback), and the
  // click its lift may produce is swallowed. The browser's own long
  // press (a context menu, selection) is the CSS's to suppress
  // (app.css, -webkit-touch-callout and user-select) and contextmenu's.
  //
  // swipe, when given, has each also take a swipe left: room(el) is
  // Press.down's, start(el, way) as one begins, false to have none,
  // move(far, past) as it goes, and end(go) once, go true for a lift that takes the
  // row; anything else that ends it is end(false). cancel, on what hold
  // returns, ends a press or a swipe as nothing, and away, the page hidden,
  // forgets the lifts as well.
  function hold(box, sel, onHold, swipe) {
    var p = new Press();
    var target = null, timer = 0, moving = false;
    // While a press is pending the whole page is watched: a second finger
    // anywhere (the bar, the other edge) or a scroll, however it started,
    // ends it. Taken off again at its end, so a list drawn again leaves
    // nothing behind on window or document.
    var watching = false, ended = null;
    function second(e) { turn(); if (p.other(e.pointerId)) { ended = e; stop(); } }
    function watch(on) {
      if (on === watching) return;
      watching = on;
      var f = on ? 'addEventListener' : 'removeEventListener';
      document[f]('pointerdown', second, true);
      window[f]('scroll', end, { capture: true, passive: true });
    }
    function swiped(go) {
      if (!moving) return;
      moving = false;
      swipe.end(go);
    }
    function stop() {
      clearTimeout(timer);
      timer = 0;
      if (target) target.classList.remove('pressing');
      target = null;
      watch(false);
      swiped(false);
    }
    function end() { p.end(); stop(); }
    function away() { end(); p.forget(); }
    function rowOf(e) {
      var t = e.target && e.target.closest ? e.target.closest(sel) : null;
      return t && box.contains(t) ? t : null;
    }
    // With a swipe the page's fingers are counted too. A press has one,
    // alone on the page from its down to its lift, whichever came first and
    // wherever the other is. And it always ends: with the last finger off
    // the page it can't hold, and what is left of it is a cancel once the
    // pointer's own event has had LIFT_MS to come, or at the next one's
    // down, or its click (turn).
    var off = 0;
    function turn() {
      if (!off) return;
      clearTimeout(off);
      off = 0;
      end();
      p.lifted(Date.now());
    }
    if (swipe) {
      var counted = { capture: true, passive: true };
      window.addEventListener('touchstart', function (e) { if (e.touches.length > 1 && !p.fired) end(); }, counted);
      window.addEventListener('touchend', function (e) {
        if (e.touches.length > 0) return;
        p.lifted(Date.now());
        if (!p.on) return;
        clearTimeout(timer);
        clearTimeout(off);
        off = setTimeout(turn, LIFT_MS);
      }, counted);
      window.addEventListener('touchcancel', away, counted);
    }
    box.addEventListener('pointerdown', function (e) {
      turn();
      // A second finger in the list ended the press at the document
      // (second), and starts nothing.
      if (e === ended) return;
      var t = rowOf(e);
      if (!t || e.button > 0) { end(); return; }
      if (!p.down(e.pointerId, e.clientX, e.clientY, swipe && swipe.room(t), t)) { stop(); return; }
      stop();
      target = t;
      t.classList.add('pressing');
      watch(true);
      timer = setTimeout(function () {
        var held = target;
        if (!held || !p.due()) return;
        held.classList.remove('pressing');
        watch(false);
        onHold(held);
      }, HOLD_MS);
    });
    box.addEventListener('pointermove', function (e) {
      if (p.move(e.pointerId, e.clientX, e.clientY, e.timeStamp)) { stop(); return; }
      if (!p.swiping || e.pointerId !== p.id) return;
      if (!moving) {
        target.classList.remove('pressing');
        if (!swipe.start(target, p.way)) { end(); return; }
        moving = true;
      }
      swipe.move(p.far, p.past());
    });
    box.addEventListener('pointerup', function (e) {
      var how = p.up(e.pointerId, Date.now(), e.clientX, e.timeStamp, rowOf(e));
      if (!how) return;
      if (how === 'swipe') swiped(true);
      stop();
    });
    box.addEventListener('pointercancel', function (e) { if (e.pointerId === p.id) end(); });
    box.addEventListener('pointerleave', function (e) { if (e.pointerId === p.id) end(); });
    box.addEventListener('contextmenu', function (e) {
      if (e.target && e.target.closest && e.target.closest(sel)) e.preventDefault();
    });
    // Ahead of the row's own click (app.js initList, bubbling on box). With
    // a swipe, ahead of whatever else the page makes of one, a click of no
    // pointer's (a key's, detail 0) is let by, and so is one on no row.
    (swipe ? window : box).addEventListener('click', function (e) {
      var row = swipe ? rowOf(e) : undefined;
      if (swipe && (e.detail === 0 || !row)) return;
      if (swipe && row === target) turn();
      if (!p.swallow(Date.now(), e.pointerId, row)) return;
      e.preventDefault();
      e.stopImmediatePropagation();
    }, true);
    return { cancel: end, away: away };
  }

  // swiping is hold with a swipe left that acts on the row, drawn one way
  // on every list: the row's face, its first child, goes with the finger
  // over a ground with the icon of what letting go will do
  // (phone-sheets.css: Archive on the accent, Trash on red, Later and Noise
  // on grey, Spam on ink),
  // then back, or on. o.standing(li) is what the row li is as it can be swiped now, null
  // for one that can't; o.began(), a swipe is about to begin; o.act(what,
  // li), which of the two this row's swipe is, asked once as it begins:
  // what the ground shows is what the lift does; o.right(what, li), where
  // given, what a swipe right does to it (swipeRight), '' for none, asked
  // only of a row that stands; o.take(what, li, act), a lift took it: true when the row leaves the list, which is then the
  // caller's to close and out of sight until the rows are drawn again, or
  // restore(li) puts it back; o.ended(), one that didn't is back where it
  // was. Until then the swipe has the page (on).
  function swiping(box, sel, onHold, o) {
    var swiped = null, taken = new WeakMap();
    function lay(s) {
      s.ground.remove();
      s.li.removeAttribute('data-swipe');
      s.face.style.transform = '';
    }
    function home() {
      var s = swiped;
      if (!s) return;
      swiped = null;
      clearTimeout(s.timer);
      lay(s);
      o.ended();
    }
    var press = hold(box, sel, onHold, {
      room: function (li) {
        var what = o.standing(li);
        return { page: window.innerWidth, row: what ? li.offsetWidth : 0, right: !!what && !!o.right && !!o.right(what, li) };
      },
      start: function (li, way) {
        var what = o.standing(li);
        if (!what) return false;
        var right = way > 0 ? o.right(what, li) : '';
        if (way > 0 && !right) return false;
        home();
        if (o.began) o.began();
        var act = right || (o.act(what, li) === 'trash' ? 'trash' : 'archive');
        var ground = document.createElement('span');
        ground.setAttribute('class', 'ground');
        ground.setAttribute('data-act', act);
        if (right) ground.setAttribute('data-way', 'right');
        ground.appendChild(icon(act));
        swiped = { what: what, act: act, right: !!right, li: li, face: li.children[0], ground: ground, timer: 0 };
        li.appendChild(ground);
        return true;
      },
      move: function (far, past) {
        swiped.li.setAttribute('data-swipe', past ? 'past' : 'on');
        swiped.face.style.transform = 'translateX(' + far + 'px)';
      },
      end: function (go) {
        var s = swiped, still = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        if (go && o.take(s.what, s.li, s.act)) {
          swiped = null;
          taken.set(s.li, s);
          s.li.setAttribute('data-swipe', 'gone');
          s.face.style.transform = s.right ? 'translateX(100%)' : 'translateX(-100%)';
          if (still) s.li.setAttribute('hidden', '');
          return;
        }
        s.li.setAttribute('data-swipe', 'back');
        s.face.style.transform = 'translateX(0)';
        if (still) home();
        else s.timer = setTimeout(home, BACK_MS);
      },
    });
    return {
      on: function () { return !!swiped; },
      // cancel ends a press or a swipe as nothing, the row back at once.
      cancel: function () { press.cancel(); home(); },
      // away: the page is hidden, and no lift has a click to come.
      away: press.away,
      restore: function (li) {
        var s = taken.get(li);
        if (!s) return;
        taken.delete(li);
        lay(s);
        li.removeAttribute('hidden');
      },
    };
  }

  // dialing makes an empty list's mark a dial between DIAL's lists: turned
  // by a finger anywhere on it, it is pulled into a groove at each (Dial),
  // its lines bending into that list's own mark on the way and the page's
  // heading rolling to that list's name; let go it comes to rest in one, and
  // then opens it. Nothing says so; the views sheet is the way VoiceOver and
  // everyone else goes. The finger is on a round of its own over the mark
  // (.dial, phone-sheets.css, there only while the list is empty), so a pull
  // still begins anywhere else, and the turned mark is drawn in it, over the
  // page's own, which is hidden (data-turned).
  // o.at() is this list's place in DIAL, -1 while it can't be left;
  // o.began(), a finger has it; o.go(view), it rests on another, DIAL_SEAT_MS
  // ago, long enough to be seen there; o.ended(), it rests on this one.
  // DIAL_HOME_MS after leaving, a page still here is as it was.
  // BOWL_Y is how far down its 15 the middle of the p's bowl is, about which
  // it turns; an icon turns about its own.
  var BOWL_Y = 6.5, DIAL_DEAD = 16, DIAL_SEAT_MS = 110, DIAL_HOME_MS = 1500;
  function dialing(o) {
    var d = new Dial(), from = -1, id = null, frame = 0, beat = 0, home = 0;
    var ways = null, shown = 0, word = null, box = el('div', 'dial'), svg = null, g = null;
    box.setAttribute('aria-hidden', 'true');
    document.body.appendChild(box);
    function name(by) { return DIAL[((from + by) % 3 + 3) % 3][1]; }
    // middle is where a list's mark has its middle, down from an icon's.
    function middle(list) { return HEADS[DIAL[list][1]] ? 0 : BOWL_Y - 7.5; }
    // ready measures the three marks, once: false where a path can't be.
    function ready() {
      if (ways) return true;
      try {
        var marks = DIAL.map(function (l, i) {
          return lines(HEADS[l[1]]).map(function (line) {
            return line.map(function (p) { return [p[0] - 7.5, p[1] - 7.5 - middle(i)]; });
          });
        });
        var all = marks.map(function (_, i) { return { '1': mates(marks, i, 1), '-1': mates(marks, i, -1) }; });
        svg = document.createElementNS(SVG, 'svg');
        svg.setAttribute('viewBox', '-7.5 -7.5 15 15');
        g = svg.appendChild(document.createElementNS(SVG, 'g'));
        for (var i = 0; i < 3; i++) g.appendChild(document.createElementNS(SVG, 'path'));
        box.appendChild(svg);
        ways = all;
      } catch (err) { /* there is no dial */ }
      return !!ways;
    }
    function draw() {
      var b = bent(d.angle), i = ((from + b.at) % 3 + 3) % 3, j = (i + b.way + 3) % 3, pairs = ways[i][b.way];
      var y = middle(i) + (middle(j) - middle(i)) * b.far - middle(from);
      g.setAttribute('transform', 'translate(0 ' + y.toFixed(3) + ') rotate(' + (d.angle - b.at * DIAL_STEP).toFixed(2) + ')');
      Array.prototype.forEach.call(g.children, function (line, k) {
        line.setAttribute('d', pairs[k] ? between(pairs[k][0], pairs[k][1], b.far) : '');
      });
      var by = Math.round(d.angle / DIAL_STEP), h = heading();
      if (by === shown || !h) return;
      if (word) word.remove();
      word = rolling(h, name(shown), name(by));
      if (by < shown) word.setAttribute('data-back', '');
      shown = by;
    }
    // rest is the page as it was, whatever it was at.
    function rest() {
      clearTimeout(beat);
      clearTimeout(home);
      if (frame) root.cancelAnimationFrame(frame);
      beat = home = frame = shown = 0;
      id = null;
      spun = '';
      d = new Dial();
      if (word) word.remove();
      word = null;
      if (svg) svg.removeAttribute('id');
      ['data-turned', 'data-held', 'data-seat'].forEach(function (a) { box.removeAttribute(a); });
    }
    function soon() { if (!frame) frame = root.requestAnimationFrame(tick); }
    function tick(now) {
      frame = 0;
      var there = d.step(now);
      draw();
      if (d.on()) soon();
      if (there) land();
    }
    function stay() {
      rest();
      if (o.ended) o.ended();
    }
    function land() {
      if (!d.by() || o.at() !== from) return stay();
      box.removeAttribute('data-held');
      box.setAttribute('data-seat', '');
      beat = setTimeout(leave, DIAL_SEAT_MS);
    }
    function leave() {
      beat = 0;
      if (o.at() !== from) return stay();
      spun = name(d.by());
      svg.setAttribute('id', 'moving'); // the mark the next page takes over (app.css, shell.css)
      home = setTimeout(rest, DIAL_HOME_MS);
      o.go(DIAL[(from + d.by()) % 3][0]);
    }
    function off(e, up) {
      if (id === null || e.pointerId !== id) return;
      id = null;
      if (up) d.up();
      else d.cancel();
      if (root.matchMedia('(prefers-reduced-motion: reduce)').matches) {
        if (frame) root.cancelAnimationFrame(frame);
        frame = 0;
        d.rest();
        draw();
        land();
      } else soon();
    }
    // angle is the finger's about the middle, null too near it.
    function angle(e) {
      var r = box.getBoundingClientRect(), x = e.clientX - (r.left + r.width / 2), y = e.clientY - (r.top + r.height / 2);
      return x * x + y * y < DIAL_DEAD * DIAL_DEAD ? null : Math.atan2(y, x) * 180 / Math.PI;
    }
    box.addEventListener('touchstart', function (e) { e.preventDefault(); }, { passive: false });
    box.addEventListener('pointerdown', function (e) {
      if (id !== null || beat || home || e.button > 0) return;
      var at = o.at();
      if (at < 0 || !ready()) return;
      from = at;
      if (o.began) o.began();
      try { box.setPointerCapture(e.pointerId); } catch (err) { /* a touch has it anyway */ }
      id = e.pointerId;
      d.down(angle(e));
      draw();
      box.setAttribute('data-turned', '');
      box.setAttribute('data-held', '');
      soon();
    });
    box.addEventListener('pointermove', function (e) {
      if (id !== null && e.pointerId === id) d.move(angle(e));
    });
    box.addEventListener('pointerup', function (e) { off(e, true); });
    // The round gone from under the finger (mail came) is a cancel.
    ['pointercancel', 'lostpointercapture'].forEach(function (t) { box.addEventListener(t, function (e) { off(e, false); }); });
    // on: it has the page, which can't be drawn again or left; not once it
    // is what is leaving.
    return { on: function () { return d.on() || !!beat; }, cancel: rest };
  }

  // armed wires dialog d's taps: act(e) runs for a click whose press went
  // down on d after it opened (a key's click, detail 0, has none and
  // always counts); a tap on the backdrop closes it. The backdrop is
  // everything the dialog's box doesn't cover, the inset beside and under
  // a floating sheet included, and a tap there targets the dialog itself:
  // its box fills it edge to edge, so nothing inside it does. The press
  // still down from what opened it neither acts nor closes. A bottom
  // sheet also drags down (dragged), and leaves by sliding down whether
  // dragged off or closed by the backdrop; a pick, Esc or a key's Cancel
  // closes it at once.
  function armed(d, act) {
    var down = false;
    var drag = d.classList.contains('sheet') && !d.classList.contains('top') ? dragged(d) : null;
    d.addEventListener('pointerdown', function () { down = true; }, true);
    d.addEventListener('click', function (e) {
      if (drag && drag.eats(e)) { e.preventDefault(); e.stopImmediatePropagation(); return; }
      var ok = down || e.detail === 0;
      down = false;
      if (!ok) { e.preventDefault(); return; }
      if (e.target === d) { e.preventDefault(); if (drag) drag.leave(); else d.close(); return; }
      act(e);
    });
  }

  // traced gives a mark's ink that has none its lines' length of 1, as
  // base.html's mark-traced has: an icon's, drawn from the one set.
  function traced(ink) {
    if (ink && !ink.hasAttribute('data-traced')) {
      Array.prototype.forEach.call(ink.querySelectorAll('path, circle'), function (p) { p.setAttribute('pathLength', '1'); });
      ink.setAttribute('data-traced', '');
    }
    return ink;
  }

  // pulling watches the page for a pull (Pull) and draws a mark with it:
  // o.mark() is the one, whose walls are drawn along the stroke from the
  // stem's foot by the distance (base.html mark-traced: their pathLength
  // is 1, so an offset of 1 is none of the mark and 0 all of it), whole
  // where the pull is a Sync (o.sync). Nothing here stops or makes a
  // scroll. o.may(crossed) says whether one may begin or go on; o.unfade()
  // ends a mark's fade for a pull that draws under it, and says whether it
  // did; o.popped, popped() or that fade has changed; o.ended, the page is
  // let go. Once the finger is up it has the page (far) until that is back.
  function pulling(o) {
    var pull = new Pull(), drew = null, lacks = 100, popped = false, bounce = 0;
    function dash(el, now) {
      el.style.strokeDashoffset = now === 100 ? '' : String(now / 100);
    }
    function draw() {
      var at = o.mark();
      var now = 100 - Math.round(Math.min(1, pull.far / PULL_PX) * 100);
      if (at !== drew) {
        if (drew && lacks !== 100) dash(drew, 100);
        drew = at;
        lacks = 100;
      }
      if (now !== lacks) {
        lacks = now;
        dash(at, now);
      }
      var unfaded = pull.far > 0 && o.unfade();
      if (unfaded || pull.crossed !== popped) {
        popped = pull.crossed;
        o.popped();
      }
    }
    function end() {
      pull.end();
      draw();
      o.ended();
    }
    // pulled looks at the page, by look: whether the pull has crossed.
    function pulled(look) {
      var back = pull.back;
      if ((pull.on || back) && !o.may(pull.crossed)) end();
      if (look()) o.sync();
      if (back && !pull.back) end();
      else draw();
    }
    var watched = { capture: true, passive: true };
    root.addEventListener('touchstart', function (e) {
      clearTimeout(bounce);
      pull.end(); // and with it that the one before had crossed
      pull.down(e.touches.length, root.scrollY, Date.now(), o.may(false));
      draw();
    }, watched);
    root.addEventListener('scroll', function () {
      pulled(function () { return pull.scroll(root.scrollY, Date.now()); });
    }, watched);
    // The last of the way can come with no scroll before the lift.
    root.addEventListener('touchend', function () {
      pulled(function () { return pull.look(root.scrollY); });
      pull.up();
      if (pull.back) bounce = setTimeout(end, BOUNCE_MS);
    }, watched);
    root.addEventListener('touchcancel', end, watched);
    return { end: end, far: function () { return pull.far; }, popped: function () { return popped; } };
  }

  // SETTLE_MS is how long a sheet takes to spring back or to leave:
  // phone-sheets.css's transition, whose end is waited for no longer.
  var SETTLE_MS = 250;

  // dragged makes bottom sheet d follow a finger down it (Drag), by touch
  // events: WebKit gives a pointer the page didn't prevent to the scroll
  // with a pointercancel, and only a touchmove's preventDefault keeps it.
  // Where the sheet is is data-drag ('on' at the finger, 'back' springing
  // back, 'out' leaving, when the backdrop fades) and its transform, the
  // one style set (the shell's own scripts set no other). A drag's lift prevents its own click, and
  // a click while the sheet leaves is eaten (eats). The close event, whichever way it came, puts it all back: the
  // views and notifications sheets are opened again.
  function dragged(d) {
    var g = new Drag(), far = 0, leaving = false, settling = 0;
    var still = root.matchMedia ? root.matchMedia('(prefers-reduced-motion: reduce)') : null;
    // place begins a motion, so any motion's then waiting is nothing.
    function place(px, how) {
      settling++;
      far = px;
      d.setAttribute('data-drag', how);
      d.style.transform = px > 0 ? 'translateY(' + Math.round(px) + 'px)' : '';
    }
    function rest() {
      settling++;
      far = 0;
      leaving = false;
      d.removeAttribute('data-drag');
      d.style.transform = '';
    }
    // then runs f once the motion just begun has ended: its transitionend,
    // or SETTLE_MS and a frame, or at once with no motion. A newer place
    // or rest makes it nothing.
    function then(f) {
      var n = ++settling;
      function run() {
        d.removeEventListener('transitionend', ended);
        clearTimeout(t);
        if (n === settling) f();
      }
      function ended(e) { if (e.target === d && e.propertyName === 'transform') run(); }
      if (still && still.matches) { run(); return; }
      d.addEventListener('transitionend', ended);
      var t = setTimeout(run, SETTLE_MS + 50);
    }
    function back() {
      if (!far) { rest(); return; }
      place(0, 'back');
      then(rest);
    }
    function leave() {
      if (leaving || !d.open) return;
      leaving = true;
      var r = d.getBoundingClientRect();
      place(far + Math.max(0, (root.innerHeight || 0) - r.top) + 16, 'out');
      then(function () { if (d.open) d.close(); else rest(); });
    }
    function touchOf(e) {
      for (var i = 0; i < e.changedTouches.length; i++) if (e.changedTouches[i].identifier === g.id) return e.changedTouches[i];
      return null;
    }
    d.addEventListener('touchstart', function (e) {
      if (leaving) return;
      var t = e.changedTouches[0], was = g.dragging;
      if (!t || e.target === d && !g.on) return; // the backdrop's
      if (!g.down(t.identifier, t.clientX, t.clientY, d.getBoundingClientRect().height, d.scrollHeight > d.clientHeight + 1, d.scrollTop) && was) back();
    }, { passive: true });
    d.addEventListener('touchmove', function (e) {
      var t = touchOf(e);
      if (!t) return;
      var how = g.move(t.identifier, t.clientX, t.clientY, e.timeStamp);
      if (!how) return;
      if (e.cancelable) e.preventDefault();
      if (how === 'drag') place(g.far, 'on');
    }, { passive: false });
    d.addEventListener('touchend', function (e) {
      var t = touchOf(e);
      if (!t) return;
      var how = g.up(t.identifier, t.clientY, e.timeStamp);
      if (!how || how === 'tap') return;
      if (e.cancelable) e.preventDefault();
      if (how === 'close') leave();
      else if (how === 'back') back();
    });
    d.addEventListener('touchcancel', function () {
      var was = g.dragging;
      g.end();
      if (was) back();
    });
    d.addEventListener('close', function () { g.end(); rest(); });
    return {
      leave: leave,
      eats: function () { return leaving; },
    };
  }

  // sheet opens the actions sheet: o.label names it to a screen reader,
  // o.title is drawn at its top as text (a subject), o.note a line of
  // pneu's own words under it, o.items its buttons ({id, label, ico}: the
  // word, its icon beside it); o.pick(id) runs after it has closed,
  // o.closed() when it has gone either way. One at a time.
  var open = null;
  function sheet(o) {
    if (open) open.close();
    var back = document.activeElement;
    var d = el('dialog', 'sheet');
    d.id = 'sheet';
    d.tabIndex = -1;
    d.setAttribute('aria-label', o.label);
    var box = el('div', 'box');
    if (o.title) box.appendChild(el('p', 'title', o.title));
    if (o.note) box.appendChild(el('p', 'ntext', o.note));
    var list = el('div', 'items');
    o.items.forEach(function (it) {
      var b = el('button', 'item', it.label);
      b.type = 'button';
      b.dataset.act = it.id;
      if (it.ico) setIcon(b, it.ico);
      list.appendChild(b);
    });
    box.appendChild(list);
    var cancel = el('button', 'item cancel', 'Cancel');
    cancel.type = 'button';
    box.appendChild(cancel);
    d.appendChild(box);
    // finish closes the sheet, once, then runs what was picked: at the
    // tap, not on the dialog's close event, which comes a task later.
    var done = false;
    function finish(picked) {
      if (done) return;
      done = true;
      if (d.open) d.close();
      if (open === handle) open = null;
      d.remove();
      if (back && back.isConnected && back.focus) back.focus({ preventScroll: true });
      if (o.closed) o.closed();
      if (picked && own.call(VERBS, picked)) o.pick(picked);
    }
    armed(d, function (e) {
      var b = e.target.closest && e.target.closest('button');
      if (b && d.contains(b)) finish(b.dataset.act || null);
    });
    var handle = { close: function () { finish(null); }, dialog: d };
    // Esc, and the backdrop (armed): closed with nothing picked.
    d.addEventListener('close', function () { finish(null); });
    document.body.appendChild(d);
    d.showModal();
    d.focus({ preventScroll: true });
    open = handle;
    return handle;
  }

  T.icon = icon;
  T.setIcon = setIcon;
  T.hold = hold;
  T.swiping = swiping;
  T.dialing = dialing;
  T.pulling = pulling;
  T.traced = traced;
  T.armed = armed;
  T.sheet = sheet;
  T.active = function () { return !!open; };
  T.start = start;
  T.traversed = traversed;
  // shell.html's root says which document this is: a fixed attribute.
  if (!document.documentElement.hasAttribute('data-shell')) start();
})(this);
