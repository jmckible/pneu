// touch.js — the phone's touch controls (docs/phone.md, "As built: step
// 3c"). Only the phone's page loads it (base.html); the desk never does.
//
// A list row's actions are a sheet a press and hold opens: not swipes,
// which fight the scroll and the edge's back gesture. The press is
// pointer events: a finger that moves past the slop, or that the browser
// takes for a scroll (pointercancel, a scroll of the page), is not a
// hold, and the click a hold's lift may still produce is swallowed, so a
// hold never opens the row as a tap does. A sheet, the tube's and
// search's included, acts only on a press that went down on it after it
// opened: the finger still down from the hold lifts over it, and that
// lift must neither pick an item nor count as a tap outside.
//
// The pure half (Press, rowActions, threadMore, levelIcon, doneText)
// runs under node (web/touch.test.js); app.js wires the rest to the
// page, as it does attn.js's chooser.
//
// The strip's buttons and the sheets' items show icons cloned from the
// page's one set (base.html phone-icons, by station-ico name); none is
// built here.
(function (root) {
  'use strict';

  var own = Object.prototype.hasOwnProperty;
  var tri = typeof module === 'object' && module.exports ? require('./triage.js') : (root.Pneu && root.Pneu.triage);

  // HOLD_MS: how long a still finger opens the row's sheet (iOS's own
  // long press is about this). SLOP_PX: how far a finger may drift and
  // still be holding, not scrolling. CLICK_GUARD_MS: how long after a
  // hold's lift its click is still swallowed.
  var HOLD_MS = 500;
  var SLOP_PX = 10;
  var CLICK_GUARD_MS = 800;

  // Press is one finger on a row, from down to its end: the hold fires
  // when HOLD_MS have passed (the caller's timer: one clock) with the
  // finger still down within SLOP_PX; a move past it, a cancel (the
  // browser took the touch for a scroll) or a lift before then ends it
  // as nothing. Only the pointer that went down is followed; a second
  // finger ends it. Times are ms, positions px.
  function Press() {
    this.on = false;
    this.fired = false;
    this.id = null;
    this.x = 0;
    this.y = 0;
    this.guard = -1; // when the last hold lifted: its click is swallowed
  }

  // down starts a press; a second finger while one is down ends both.
  Press.prototype.down = function (id, x, y) {
    if (this.on) { this.end(); return false; }
    this.on = true;
    this.fired = false;
    this.id = id;
    this.x = x;
    this.y = y;
    return true;
  };

  // move reports whether it ended the press: the finger left the slop.
  Press.prototype.move = function (id, x, y) {
    if (!this.on || id !== this.id || this.fired) return false;
    var dx = x - this.x, dy = y - this.y;
    if (dx * dx + dy * dy <= SLOP_PX * SLOP_PX) return false;
    this.end();
    return true;
  };

  // due is the hold's timer: it reports, once, that the hold fires,
  // if the press is still on.
  Press.prototype.due = function () {
    if (!this.on || this.fired) return false;
    this.fired = true;
    return true;
  };

  // up is the finger lifting: 'hold' when the hold fired (its click is
  // swallowed for CLICK_GUARD_MS), else 'tap' (the row's own click goes
  // on), or '' for a pointer this press isn't following.
  Press.prototype.up = function (id, t) {
    if (!this.on || id !== this.id) return '';
    var held = this.fired;
    this.end();
    if (held) this.guard = t;
    return held ? 'hold' : 'tap';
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
    this.on = false;
    this.id = null;
  };

  // swallow reports whether a click at t is the lift of a hold.
  Press.prototype.swallow = function (t) {
    if (this.guard < 0 || t - this.guard > CLICK_GUARD_MS) return false;
    this.guard = -1;
    return true;
  };

  // VERBS are the sheet's words for each write; LEVEL the attention item.
  var VERBS = {
    archive: 'Archive', trash: 'Trash', spam: 'Spam', star: 'Star', unstar: 'Unstar',
    unread: 'Mark unread', read: 'Mark read', attention: 'Attention…',
  };

  // ICONS: each write's icon in the set; LEVEL_ICONS a level's, its
  // list's (Inbox's tray for today, Noise's struck bell for never).
  var ICONS = {
    archive: 'archive', trash: 'trash', spam: 'spam', star: 'starred', unstar: 'starred',
    unread: 'unread', read: 'read', more: 'more',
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

  // threadMore is the thread's More sheet: what its strip has no room
  // for. inView is the thread's data-in (the list it was opened from).
  // Attention is the strip's own level button.
  function threadMore(inView) {
    return tri.skip('spam', inView, true) ? [] : [item('spam')];
  }

  // doneText is the toast after a write: what was done, and to what.
  function doneText(label, subject) {
    var s = typeof subject === 'string' ? subject.trim() : '';
    return s ? label + ': ' + s : label;
  }

  var T = {
    HOLD_MS: HOLD_MS, SLOP_PX: SLOP_PX, CLICK_GUARD_MS: CLICK_GUARD_MS, Press: Press,
    VERBS: VERBS, ICONS: ICONS, rowActions: rowActions, threadMore: threadMore, levelIcon: levelIcon,
    doneText: doneText,
  };
  if (typeof module === 'object' && module.exports) {
    module.exports = T;
    return;
  }
  var Pneu = (root.Pneu = root.Pneu || {});
  Pneu.touch = T;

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
  function hold(box, sel, onHold) {
    var p = new Press();
    var target = null, timer = 0;
    // While a press is pending the whole page is watched: a second finger
    // anywhere (the bar, the other edge) or a scroll, however it started,
    // ends it. Taken off again at its end, so a list drawn again leaves
    // nothing behind on window or document.
    var watching = false, ended = null;
    function second(e) { if (p.other(e.pointerId)) { ended = e; stop(); } }
    function watch(on) {
      if (on === watching) return;
      watching = on;
      var f = on ? 'addEventListener' : 'removeEventListener';
      document[f]('pointerdown', second, true);
      window[f]('scroll', end, { capture: true, passive: true });
    }
    function stop() {
      clearTimeout(timer);
      timer = 0;
      if (target) target.classList.remove('pressing');
      target = null;
      watch(false);
    }
    function end() { p.end(); stop(); }
    box.addEventListener('pointerdown', function (e) {
      // A second finger in the list ended the press at the document
      // (second), and starts nothing.
      if (e === ended) return;
      var t = e.target && e.target.closest ? e.target.closest(sel) : null;
      if (!t || !box.contains(t) || e.button > 0) { end(); return; }
      if (!p.down(e.pointerId, e.clientX, e.clientY)) { stop(); return; }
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
    box.addEventListener('pointermove', function (e) { if (p.move(e.pointerId, e.clientX, e.clientY)) stop(); });
    box.addEventListener('pointerup', function (e) {
      if (p.up(e.pointerId, Date.now())) stop();
    });
    box.addEventListener('pointercancel', function (e) { if (e.pointerId === p.id) end(); });
    box.addEventListener('pointerleave', function (e) { if (e.pointerId === p.id) end(); });
    box.addEventListener('contextmenu', function (e) {
      if (e.target && e.target.closest && e.target.closest(sel)) e.preventDefault();
    });
    // Ahead of the row's own click (app.js initList, bubbling on box).
    box.addEventListener('click', function (e) {
      if (!p.swallow(Date.now())) return;
      e.preventDefault();
      e.stopImmediatePropagation();
    }, true);
  }

  // armed wires dialog d's taps: act(e) runs for a click whose press went
  // down on d after it opened (a key's click, detail 0, has none and
  // always counts); a tap on the backdrop closes it. The backdrop is
  // everything the dialog's box doesn't cover, the inset beside and under
  // a floating sheet included, and a tap there targets the dialog itself:
  // its box fills it edge to edge, so nothing inside it does. The press
  // still down from what opened it neither acts nor closes.
  function armed(d, act) {
    var down = false;
    d.addEventListener('pointerdown', function () { down = true; }, true);
    d.addEventListener('click', function (e) {
      var ok = down || e.detail === 0;
      down = false;
      if (!ok) { e.preventDefault(); return; }
      if (e.target === d) { e.preventDefault(); d.close(); return; }
      act(e);
    });
  }

  // sheet opens the actions sheet: o.label names it to a screen reader,
  // o.title is drawn at its top as text (a subject), o.items its buttons
  // ({id, label, ico}: the word, its icon beside it); o.pick(id) runs
  // after it has closed, o.closed() when it has gone either way. One at
  // a time.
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
  T.armed = armed;
  T.sheet = sheet;
  T.active = function () { return !!open; };
})(this);
