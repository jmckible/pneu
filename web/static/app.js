// app.js — keyboard, list selection, thread rendering, sync refresh.
//
// Message HTML never touches this document: it goes through
// Pneu.renderMailFrame (mailframe.js) into a sandboxed srcdoc frame. Every
// string this file puts into the page goes through textContent.
(function () {
  'use strict';

  var Pneu = (window.Pneu = window.Pneu || {});
  var body = document.body;
  // The phone listener's page (base.html data-phone; docs/phone.md, "As
  // built: step 3b"): its own light and dark, no desk theme to follow, its
  // stream reopened on every return (resume.js), and what only the
  // server's terminal can do named as such.
  var phone = 'phone' in body.dataset;
  var origin = body.dataset.origin || location.origin;
  var panes = document.getElementById('panes');
  var tube = Pneu.tube || null; // tube.js, in <head>
  var touch = phone ? Pneu.touch || null : null; // touch.js, the phone's page only
  var lastKey = 0;
  var tri = Pneu.triage || null; // base.html loads triage.js; see `ready` below
  // The list's motion (motion.js); without it every change is instant.
  var mo = Pneu.motion || null;
  function moving() { return !!(mo && !mo.still()); }
  // Client mode's link (link.js): null on a server, whose hello has none.
  var lk = Pneu.link || null;
  var linkInfo = null;

  function storage(fn) {
    try { return fn(window.sessionStorage); } catch (e) { return null; }
  }

  // local: the same for localStorage, which outlives the window (learned
  // key hints, the last visit to Spam).
  function local(fn) {
    try { return fn(window.localStorage); } catch (e) { return null; }
  }

  var reduceMotion = window.matchMedia ? window.matchMedia('(prefers-reduced-motion: reduce)') : null;
  function still() { return !!(reduceMotion && reduceMotion.matches); }

  // windowId names this page load to the server (X-Pneu-Window on every
  // write), which echoes it as a `view` event's from: the one event this
  // page may skip, its own write. A hint only; the server trusts nothing
  // on it.
  var windowId = (function () {
    var b = new Uint8Array(16), out = '';
    window.crypto.getRandomValues(b);
    for (var i = 0; i < b.length; i++) out += (b[i] < 16 ? '0' : '') + b[i].toString(16);
    return out;
  })();

  // writeHeaders adds the window id to a write's headers.
  function writeHeaders(h) {
    h = h || {};
    h['X-Pneu-Window'] = windowId;
    return h;
  }
  Pneu.writeHeaders = writeHeaders; // actions.js: POST /unsubscribe

  // pageLabel is where in the view generation doc's panes were rendered
  // (base.html data-epoch/data-gen, read before the query).
  function pageLabel(doc) {
    var b = doc && doc.body;
    return b && Pneu.triage ? Pneu.triage.viewLabel(b.dataset.epoch, b.dataset.gen) : null;
  }

  // ---- panes and cursors --------------------------------------------------
  // A page holds up to two panes inside #panes: L, the thread list, and T,
  // the open thread. Below the split width only the one the URL names
  // (`primary`) shows and the page works as separate navigations. At the
  // split width (initSplit) both show side by side, `focus` says which one
  // the keys drive, and either can be replaced by content fetched from its
  // own page (fetchMain). initList/initThread take the element to drive and
  // drop whatever they drove before.

  // label: the view generation a pane was rendered at; need: what it must
  // be at least, from hello and `view` (onView). A pane behind its need is
  // fetched again. T.wrote: the newest generation a write this page made
  // on the open thread succeeded at (wroteOpen).
  var L = { root: document.querySelector('main.list'), items: [], sel: -1, url: location.pathname + location.search, title: document.title, label: null, need: null, render: 0 };
  var T = { root: document.querySelector('main.thread'), items: [], sel: -1, url: null, pending: null, abort: null, label: null, need: null, wrote: null };
  // B, a reply's page on the desk: the draft's main (compose.js's) takes
  // the list's place, and the thread it answers loads beside it ("the
  // thread beside a reply", below). null on every other page.
  var B = (function () {
    var root = phone ? null : document.querySelector('main.compose[data-beside]');
    return root && { root: root, url: root.dataset.beside, loading: false, held: null, y: {}, stop: null, kept: null, down: false };
  })();
  var primary = T.root ? 'thread' : L.root ? 'list' : B ? 'compose' : null;
  var focus = primary;
  var split = false;

  function cur(c) { return c.items[c.sel] || null; }

  function selKey() { return 'pneu:sel:' + L.url; }

  // how places the list's cursor (motion.js Cursor.to): absent, at once;
  // 'glide' for a key or a click; 'keep' when the caller moves it in step
  // with rows closing or opening.
  function select(c, i, scroll, how) {
    if (!c.items.length) return;
    i = Math.max(0, Math.min(c.items.length - 1, i));
    if (c === T && i !== c.sel) {
      cancelActions(); // the cursor moved
      if (Pneu.attn && T.root) Pneu.attn.cancelFor(T.root);
    }
    if (c === L && i !== c.sel && Pneu.attn && c.items[c.sel]) Pneu.attn.cancelFor(c.items[c.sel]); // m's chooser is the old row's
    var was = c.items[c.sel];
    if (was) was.classList.remove('selected');
    c.sel = i;
    var el = c.items[i];
    el.classList.add('selected');
    if (c === L && L.cursor && how !== 'keep') L.cursor.to(el, how);
    if (c === T) { syncMark(was); syncMark(el); } // the highlight shows on the cursor only
    if (c === T && touch) replySync();
    syncKeybar();
    if (c === L) {
      storage(function (s) {
        s.setItem(selKey(), el.dataset.thread || '');
        s.setItem(selKey() + ':a', el.dataset.account || '');
        s.setItem(selKey() + ':i', String(i));
      });
      updatePager();
    }
    if (scroll !== false) {
      if (c === T) alignMessage(i);
      else rowInView(el, how === 'glide');
    }
  }

  // rowInView brings a list row into view. Stacked, the list is a few rows
  // above the thread, there to show what's around the open one, so its
  // cursor keeps to the middle, easing there for a key (glide); otherwise
  // the list moves only as it must.
  function rowInView(el, glide) {
    if (split && lay.stack && glide && moving() && L.root) mo.scrollTo(L.root, mo.target(L.root, el, 'center'));
    else el.scrollIntoView({ block: split && lay.stack ? 'center' : 'nearest' });
  }

  // alignMessage puts message i at the top of the thread's scroller, below
  // the sticky title in the split (where it ends, measured here: --title-h);
  // the first goes to the very top, so the subject shows when narrow too.
  // A key's move (glide: n/p) eases there; opening a thread lands at once.
  function alignMessage(i, glide) {
    var scroller = split && T.root ? T.root : window;
    var sc = split && T.root ? T.root : document.scrollingElement;
    glide = glide && moving();
    if (i === 0) {
      if (glide) mo.scrollTo(sc, 0);
      else scroller.scrollTo({ top: 0, behavior: 'instant' });
      return;
    }
    var h1 = split && T.root.querySelector(':scope > h1');
    if (h1) T.root.style.setProperty('--title-h', (h1.getBoundingClientRect().bottom - T.root.getBoundingClientRect().top) + 'px');
    if (glide) mo.scrollTo(sc, mo.target(sc, T.items[i], 'start'));
    else T.items[i].scrollIntoView({ block: 'start', behavior: 'instant' });
  }

  // syncHere names, at the sticky title's right end, the message the
  // title is over once that message's sender line has scrolled under it (the
  // split only): its sender and "n of N", from the header's own text.
  function syncHere() {
    var h1 = T.root && T.root.querySelector(':scope > h1'), here = h1 && h1.querySelector(':scope > .here');
    if (!here) return;
    if (B) { syncAnswered(here); return; }
    var a = null;
    if (split) {
      var edge = h1.getBoundingClientRect().bottom;
      for (var i = 0; i < T.items.length; i++) {
        var r = T.items[i].getBoundingClientRect();
        if (r.top >= edge) break;
        if (r.bottom > edge) a = T.items[i];
      }
      var from = a && a.querySelector(':scope > header > .from');
      if (from && from.getBoundingClientRect().bottom > edge) a = null;
    }
    var name = a && a.querySelector(':scope > header .name'), pos = a && a.querySelector(':scope > header .pos');
    var key = a ? (name ? name.textContent : '') + '\n' + (pos ? pos.textContent : '') : '';
    if (here.__key === key) return;
    here.__key = key;
    here.textContent = '';
    if (!a) return;
    var n = document.createElement('span');
    n.className = 'name';
    n.textContent = name ? name.textContent : '';
    here.append(n, pos ? ' · ' + pos.textContent : '');
  }

  // watchHere keeps syncHere current for root: on its scroll, and on any
  // message changing size (a toggle, a frame filling in, a refresh), at
  // most once a frame.
  var hereRO = null, hereRAF = 0;
  function watchHere(root) {
    function later() { if (!hereRAF) hereRAF = requestAnimationFrame(function () { hereRAF = 0; syncHere(); }); }
    root.addEventListener('scroll', later, { passive: true });
    if (hereRO) hereRO.disconnect();
    hereRO = window.ResizeObserver ? new ResizeObserver(later) : null;
    if (hereRO) T.items.forEach(function (a) { hereRO.observe(a); });
    later();
  }

  // n/p: the next or previous message, expanded and at the top. Leaving one
  // doesn't collapse it.
  function step(delta) {
    return function () {
      if (!T.items.length) return;
      var i = Math.max(0, Math.min(T.items.length - 1, T.sel < 0 ? 0 : T.sel + delta));
      select(T, i, false);
      if (T.items[i].classList.contains('collapsed')) toggle(T.items[i]);
      alignMessage(i, true);
    };
  }

  function move(c, delta, then) {
    return function () {
      select(c, c.sel < 0 ? 0 : c.sel + delta, undefined, 'glide');
      if (then) then();
    };
  }

  function setPrimary(kind) {
    primary = kind;
    if (panes) panes.dataset.primary = kind || '';
    syncKeys();
  }

  function setFocus(kind) {
    focus = kind;
    if (panes) panes.dataset.focus = kind || '';
    // Keys typed into a mail frame go to the frame's document; take focus
    // back so the list's keys come from this one.
    var a = document.activeElement;
    if (kind !== 'thread' && a && a.tagName === 'IFRAME') { a.blur(); window.focus(); }
    // The thread pane holds DOM focus while it has the keys, so Space,
    // arrows and PageDown scroll it natively.
    // (Not when focus is already inside it, e.g. on a link in a mail frame.)
    if (kind === 'thread' && T.root && !T.root.contains(document.activeElement)) T.root.focus({ preventScroll: true });
    if (kind !== 'thread' && T.root && document.activeElement === T.root) T.root.blur();
    syncKeys();
  }

  // syncKeys shows the footer's key list for the pane that has the keys.
  function syncKeys() {
    var k = reading() ? 'beside' : activeKind() || (document.querySelector('main.compose') ? 'compose' : '');
    if (k) body.dataset.keys = k;
    else delete body.dataset.keys;
  }

  // scrollThread: j/k on a thread scroll it three lines (the pane in the
  // split, the page when narrow), eased so a held key glides; n/p move
  // between messages.
  function scrollThread(dir) {
    return function () {
      var line = parseFloat(getComputedStyle(body).lineHeight) || 19.6;
      if (moving()) { mo.scrollBy(split && T.root ? T.root : document.scrollingElement, dir * 3 * line); return; }
      var opts = { top: dir * 3 * line, behavior: 'instant' };
      if (split && T.root) T.root.scrollBy(opts);
      else window.scrollBy(opts);
    };
  }

  // activeKind is the pane the keys drive: the focused one when split, else
  // the one the URL names. null while a reply's draft has the keys: its
  // fields own them, as on any compose page.
  function activeKind() {
    var k = split ? focus : primary;
    if (k === 'compose') return null;
    if (k === 'list' && !L.root) k = T.root ? 'thread' : null;
    if (k === 'thread' && !T.root) k = L.root ? 'list' : null;
    return k;
  }

  // ---- list page ----------------------------------------------------------

  // The server sends Referrer-Policy: no-referrer, so document.referrer is
  // always empty; the list a thread was opened from is remembered here.
  var FROM_KEY = 'pneu:from'; // {list: path+query, thread: path}
  // The index view the split pane shows beside a thread opened directly
  // (reload, resize, link): every list page writes its own path+query here.
  var VIEW_KEY = 'pneu.view';

  // homeURL is the inbox to go back to: on the phone, the local inbox's
  // shell in the Home Screen app, and in a tab that has shown it. The app
  // is asked for itself: a notification opens its thread in a page of its
  // own, whose storage has never seen the shell.
  function homeURL() {
    return touch && (navigator.standalone === true || storage(function (s) { return s.getItem(touch.SHELL_KEY); })) ? tri.SHELL_PATH : '/';
  }

  // storedView is the way back with no list to name: the last list this
  // tab showed, or the inbox.
  function storedView() {
    var v = storage(function (s) { return s.getItem(VIEW_KEY); });
    var list = tri ? tri.listURL(v) : '/';
    return list === '/' ? homeURL() : list;
  }
  Pneu.storedView = storedView; // compose.js: the card's way back with no page to name

  function openRow() {
    var row = cur(L);
    if (!row || !row.dataset.url) return;
    if (B) { location.href = row.dataset.url; return; } // the draft is kept as the page goes
    if (split) {
      delete noRead[rowId(row.dataset.account, row.dataset.thread)]; // an explicit open reads
      show(row.dataset.url, { history: 'push', focus: 'thread' });
      return;
    }
    // The phone opens only a thread path as the server makes one, and
    // leaves nothing in the tab for any other.
    var to = touch ? tri.threadPath(row.dataset.url) : row.dataset.url;
    if (!to) { flash('This row has no thread to open', 'error'); return; }
    storage(function (s) {
      var v = { list: location.pathname + location.search, thread: to };
      if (touch) {
        v.at = Date.now(); // the phone's thread page claims it once, at once (claimOpened)
        // The threads under this one, as drawn, for an archive to open next.
        v.next = tri.nextPaths(L.items.slice(L.items.indexOf(row) + 1).map(function (r) { return r.dataset.url; }));
      }
      s.setItem(FROM_KEY, JSON.stringify(v));
    });
    location.href = to;
  }

  // from is the desk's: the remembered list for this thread page, if it
  // opened it. The phone's is its history entry's (openedFrom).
  function from() {
    var v = null;
    try { v = JSON.parse(storage(function (s) { return s.getItem(FROM_KEY); })); } catch (e) { /* none */ }
    if (!v || typeof v.list !== 'string' || !tri || tri.listURL(v.list) !== v.list) return null;
    v.here = v.thread === location.pathname;
    return v;
  }

  function rowKey(r) { return { thread: r.dataset.thread, account: r.dataset.account }; }

  // keyed: a hardware keyboard is driving the phone's list, which then
  // draws its selection (app.css main.list.keyed), so a key that acts on
  // the selection acts on a row in sight. A touch puts it away again.
  var keyed = false;
  function setKeyed(on) {
    keyed = on;
    if (L.root) L.root.classList.toggle('keyed', on);
  }
  if (phone) {
    document.addEventListener('pointerdown', function (e) {
      if (keyed && e.pointerType === 'touch') setKeyed(false);
    }, true);
  }

  // A sender's photo that fails to load (gone from contacts since the
  // page was drawn) goes, and the monogram's initials under it show:
  // with alt="" and a size, both engines would still draw a broken-image
  // mark over them (docs/contacts.md C6). This script is deferred, so a
  // photo that failed before it ran is found by its state.
  if (phone) {
    var dropPhoto = function (img) {
      if (img && img.tagName === 'IMG' && img.parentNode && img.parentNode.classList &&
          img.parentNode.classList.contains('mono')) img.remove();
    };
    document.addEventListener('error', function (e) { dropPhoto(e.target); }, true);
    Array.prototype.forEach.call(document.querySelectorAll('.mono > img'), function (img) {
      if (img.complete && !img.naturalWidth) dropPhoto(img);
    });
  }

  // initList drives root: the page's own list, or one fetched into the left
  // pane (which replaced the previous element, and its listeners with it).
  // want ({thread, account, index}) places the cursor; without it the cursor
  // this list last had in this tab comes back.
  function initList(root, want, scroll) {
    if (Pneu.attn && L.root) Pneu.attn.cancelFor(L.root);
    if (swipes) swipes.cancel();
    L.root = root;
    L.render++;
    L.items = Array.prototype.slice.call(root.querySelectorAll('li.row'));
    L.sel = -1;
    var ol = root.querySelector('ol');
    // No cursor drawn on the phone: the selection stays as state (a held
    // row's sheet acts on it), drawn only while a keyboard drives the list
    // (setKeyed), and every reader of L.cursor takes null.
    L.cursor = mo && ol && !phone ? new mo.Cursor(ol) : null;
    if (phone) root.classList.toggle('keyed', keyed);
    // What this render showed, for telling new mail in the next (loadList).
    L.shown = { url: L.url, keys: L.items.map(function (r) { return rowId(r.dataset.account, r.dataset.thread); }) };
    if (!want) {
      // A thread triaged away from its own page is gone: keep its slot.
      var saved = storage(function (s) { return [s.getItem(selKey()), s.getItem(selKey() + ':a'), s.getItem(selKey() + ':i')]; }) || [];
      want = tri ? tri.savedCursor(saved[0], saved[1], saved[2]) : null;
    }
    var start = tri ? tri.restoreIndex(L.items.map(rowKey), want) : 0;
    select(L, start, scroll !== undefined ? scroll : start > 0);
    updatePager();
    rememberView(L.url);
    root.addEventListener('click', function (e) {
      // The pager row's < and > are the keys: the split swaps the pane.
      var pg = e.target.closest('.pager a[rel]');
      if (pg) {
        if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        whenReady(page(pg.rel === 'next' ? 1 : -1))();
        return;
      }
      var row = e.target.closest('li.row');
      if (!row || e.target.closest('a')) return;
      if (touch && L.items.indexOf(row) < 0) return; // leaving: out of sight
      // The phone's row's own Actions button: the sheet a hold opens, for
      // whoever can only click (VoiceOver, a keyboard, Switch Control).
      if (touch && e.target.closest('button.acts')) { rowSheet(row); return; }
      if (L.cursor) L.cursor.settle();
      select(L, L.items.indexOf(row), false, 'glide');
      openRow(); // a click is an open, as Enter is
    });
    var sw = touch && root.querySelector(':scope > .sweep .sweep-all');
    if (sw) {
      sweepButton();
      sw.addEventListener('click', whenReady(sweepAll));
    }
  }

  // ---- the tube ------------------------------------------------------------
  // The views are stations down the tube, the left column (base.html,
  // app.css #tube); the capsule sits on the active one. Moving it between
  // pages, lighting a station and the fold before the first render are
  // tube.js's. Here: the view a list fetched beside a thread names, the
  // search station, the Spam station's light, the fold as the window
  // changes, and the easter egg.

  var navEl = document.getElementById('tube');
  // Where leaving a search (× or Esc) goes: the view it was started from.
  // Every other list notes itself in the tab (PRESEARCH_KEY); a search
  // takes the note once, as its page loads, into its own history entry
  // (history.state.presearch), so Back to an older search, or a reload,
  // returns where that search began, not to the last view the tab saw.
  // searchFrom is that entry's; setURL and page carry it to the entries
  // the split adds.
  var PRESEARCH_KEY = 'pneu:presearch';
  var searchFrom = (function () {
    var st = history.state;
    return st && typeof st.presearch === 'string' && tri ? tri.listURL(st.presearch) : null;
  })();

  // rememberView notes a list URL that isn't a search, for leaving one;
  // a search's page takes the note into its history entry.
  function rememberView(url) {
    if (!tube || !url || !tri || tri.pathKind(url) !== 'list') return;
    if (tube.stationOf(url) !== 'q') {
      storage(function (s) { s.setItem(PRESEARCH_KEY, url); });
      return;
    }
    if (!searchFrom) searchFrom = tri.listURL(storage(function (s) { return s.getItem(PRESEARCH_KEY); }));
    if (!history.state || history.state.presearch !== searchFrom) {
      history.replaceState(Object.assign({}, history.state, { presearch: searchFrom }), '');
    }
    var x = navEl && navEl.querySelector('.q .x');
    if (x) x.setAttribute('href', searchFrom);
  }

  function presearch() {
    if (searchFrom) return searchFrom;
    var v = storage(function (s) { return s.getItem(PRESEARCH_KEY); });
    return tri ? tri.listURL(v) : '/';
  }

  // withSearchFrom adds the search's return view to a history state the
  // split writes while its list is a search.
  function withSearchFrom(st) {
    if (searchFrom && tube && tube.stationOf(L.url) === 'q') st.presearch = searchFrom;
    return st;
  }

  // markNav lights url's station, as the server does for a list page: a
  // list fetched beside a thread (the thread page has no view of its own)
  // names its view this way. A search lights the search station, with its
  // query.
  function markNav(url) {
    if (!navEl || !tube) return;
    // The capsule leaving its station abandons the easter egg's trip; a
    // refresh of the same list doesn't.
    var on = navEl.querySelector('.cap');
    on = on && on.closest('[data-station]');
    if (!on || on.dataset.station !== tube.stationOf(url)) stopEgg();
    tube.place(url, presearch());
  }

  // The search station turns into a field (/ or a click): Enter searches,
  // Esc or leaving it puts the station back. On a search page it starts
  // with the query. With the tube folded the field floats beside it
  // (app.css).
  var searchForm = null;

  function openSearch() {
    if (phone && openFind()) return;
    var stop = navEl && navEl.querySelector('.q');
    if (!stop) return;
    if (searchForm) { searchForm.querySelector('input').focus(); return; }
    var qt = stop.querySelector('.qt');
    Array.prototype.forEach.call(stop.children, function (c) { if (!c.classList.contains('cap')) c.hidden = true; });
    var f = el('form');
    f.action = '/search';
    f.method = 'get';
    f.setAttribute('role', 'search');
    f.appendChild(el('kbd', null, '/'));
    var input = el('input');
    input.name = 'q';
    input.type = 'search';
    input.autocomplete = 'off';
    input.placeholder = 'search mail';
    input.setAttribute('aria-label', 'Search mail');
    input.value = qt ? qt.textContent : '';
    f.appendChild(input);
    stop.insertBefore(f, stop.firstChild);
    searchForm = f;
    f.addEventListener('submit', function (e) {
      if (!input.value.trim()) { e.preventDefault(); closeSearchField(); return; }
      f.dataset.sent = '';
    });
    input.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      e.stopPropagation();
      closeSearchField();
    });
    input.addEventListener('blur', function () {
      setTimeout(function () { if (searchForm === f && !('sent' in f.dataset)) closeSearchField(); }, 0);
    });
    // Folded, the field is fixed beside the column (app.css): at the
    // station's height.
    input.style.setProperty('--q-top', stop.getBoundingClientRect().top + 'px');
    input.focus();
    input.select();
    if (tube) tube.reveal(stop);
  }

  function closeSearchField() {
    var f = searchForm;
    if (!f) return;
    searchForm = null;
    var stop = f.parentNode;
    f.remove();
    if (stop) Array.prototype.forEach.call(stop.children, function (c) { c.hidden = false; });
  }

  function searching() { return !!searchForm; }

  // leaveSearch: × or Esc on a search goes back to the view before it.
  function leaveSearch() {
    if (!tube || tube.stationOf(L.url) !== 'q') return false;
    location.assign(presearch());
    return true;
  }

  // Tab onto a station the short window has scrolled away: show it. As
  // the window changes, the lit one.
  if (navEl && tube) {
    navEl.addEventListener('focusin', function (e) { tube.reveal(e.target.closest('[data-station]') || e.target); });
    window.addEventListener('resize', tube.revealActive);
  }

  if (navEl) navEl.addEventListener('click', function (e) {
    var a = e.target.closest('a');
    if (!a || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    if (a.closest('.q.ghost')) { e.preventDefault(); openSearch(); return; }
    if (a.classList.contains('x')) { e.preventDefault(); location.assign(presearch()); }
  });

  (function () { var x = navEl && navEl.querySelector('.q .x'); if (x) x.setAttribute('href', presearch()); })();

  // The fold: the window's layout (triage.js layout, tube.js measured it
  // before the first render) kept as the window changes. The tube's width
  // animates (app.css, 260ms) once the page has settled; the capsule rides
  // inside its station, so it stays on it throughout. A crossing of the
  // split width is initSplit's.
  // The window may have changed since tube.js folded the tube for the
  // first paint: this decision is the one that holds.
  var lay = tube ? tube.layout() : { split: false, stack: false, fold: false };
  if (tube) tube.fold(lay.fold);
  var onSplitChange = null;

  function relayout() {
    if (!tube) return;
    var now = tube.layout();
    if (now.fold !== lay.fold) { stopEgg(); tube.fold(now.fold); }
    var crossed = now.split !== lay.split || now.stack !== lay.stack;
    lay = now;
    if (crossed && onSplitChange) onSplitChange();
  }

  window.addEventListener('resize', relayout);
  requestAnimationFrame(function () { requestAnimationFrame(function () { document.documentElement.classList.add('tube-anim'); }); });

  // ---- the easter egg -----------------------------------------------------
  // A click on the mark while sync is healthy (SPEC "Layout"). The mark is a
  // valve: it turns a quarter open, the capsule falls down the tube to the
  // floor (the foot's rule, or folded the column's bottom), rattling each
  // label it passes, lands in a puff of dust, bounces twice, rests, is
  // sucked home, and the valve closes with a blink of the mark's bowl. One
  // click in eight (tube.js eggKind) plays the older egg, the cork: up out
  // through the mark, which wobbles, and back with a bounce. The timings are
  // tube.js eggPlan's. A stand-in pill flies either, in a layer the size of
  // the column that clips it (app.css .egg), while the capsule waits unseen:
  // the stations' own scroller would clip the trip. Nothing under reduced
  // motion; a click meanwhile is ignored; keys and navigation don't wait for
  // it: a station-to-station navigation doesn't travel (tube.js), and one
  // that stays on the page (the split's list, a fold) abandons it.
  var egg = null; // the running egg's stop
  var EGG_KEY = 'pneu:egg'; // sessionStorage, 'drop' or 'cork': forces the egg, for testing

  function playEgg() {
    var cap = navEl && navEl.querySelector('.cap');
    var mark = document.querySelector('#mark .mark');
    if (egg || still() || !tube || !cap || !cap.animate || !mark) return;
    var kind = tube.eggKind(Math.random(), storage(function (s) { return s.getItem(EGG_KEY); }));
    egg = (kind === 'cork' ? cork : drop)(cap, mark);
  }

  function stopEgg() { if (egg) egg(); }
  window.addEventListener('pagehide', stopEgg);

  // eggRun holds one egg's animations and timers; stop ends them all and
  // cleans up, once.
  function eggRun(kind, cleanup) {
    var r = { anims: [], timers: [], over: false };
    navEl.dataset.egg = kind;
    r.add = function (a) { r.anims.push(a); return a; };
    r.at = function (ms, fn) { r.timers.push(setTimeout(fn, ms)); };
    r.stop = function () {
      if (r.over) return;
      r.over = true;
      r.timers.forEach(clearTimeout);
      r.anims.forEach(function (a) { a.cancel(); });
      cleanup();
      navEl.classList.remove('away', 'egging');
      delete navEl.dataset.egg;
      if (egg === r.stop) egg = null;
    };
    return r;
  }

  // eggLayer puts the stand-in pill over the capsule, in its clipping layer.
  function eggLayer(cap) {
    var t = navEl.getBoundingClientRect(), c = cap.getBoundingClientRect();
    var layer = el('div', 'egg'), pill = el('span', 'pill');
    layer.setAttribute('aria-hidden', 'true');
    var x = c.left - t.left - navEl.clientLeft, y = c.top - t.top - navEl.clientTop;
    pill.style.left = x + 'px';
    pill.style.top = y + 'px';
    layer.appendChild(pill);
    navEl.appendChild(layer);
    return { layer: layer, pill: pill, x: x, y: y, t: t, c: c };
  }

  // keyed turns [ms, props, easing] stops into keyframes over total ms.
  function keyed(stops, total) {
    return stops.map(function (s) {
      var k = { offset: Math.min(1, Math.max(0, s[0] / total)) };
      Object.keys(s[1]).forEach(function (p) { k[p] = s[1][p]; });
      if (s[2]) k.easing = s[2];
      return k;
    });
  }

  // The valve's spring: a small overshoot past the quarter turn.
  var VALVE = 'linear(0, 0.45 14%, 0.88 30%, 1.07 46%, 1.08 54%, 1.03 70%, 0.995 86%, 1)';
  var UP = 'cubic-bezier(.33,.66,.66,1)', DOWN = 'cubic-bezier(.33,0,.66,.33)';

  function drop(cap, mark) {
    var L = eggLayer(cap), c = L.c, t = L.t;
    // The floor: the foot's rule, or, folded (no foot), the column's bottom.
    var foot = navEl.querySelector('.foot');
    var floor = t.bottom - navEl.clientTop;
    if (foot && foot.getClientRects().length) floor = Math.min(floor, foot.getBoundingClientRect().top);
    var p = tube.eggPlan(floor - c.bottom), D = p.drop;
    var r = eggRun('drop', function () { L.layer.remove(); });
    navEl.classList.add('egging');
    var FALL = 'cubic-bezier(' + tube.FALL.join(',') + ')';
    var at = function (y) { return { translate: '0px ' + y + 'px' }; };
    var sc = function (sx, sy, top) { return { scale: sx + ' ' + sy, transformOrigin: top ? '50% 0%' : '50% 100%' }; };

    // The capsule: where (translate) and its squash and stretch (scale,
    // from its foot on the floor, from its head going home).
    var move = [[0, at(0), 'cubic-bezier(.3,.7,.4,1)'], [90, at(-2), 'ease-in'], [p.valve, at(0), FALL], [p.impact, at(D)]];
    var form = [[0, sc(1, 1), 'cubic-bezier(.3,.7,.4,1)'], [90, sc(1.06, 0.82), 'ease-in'], [p.valve, sc(1, 1), FALL],
      [p.impact, sc(1, p.stretch)], [p.impact + 20, sc(1.6, 0.5)], [p.impact + p.squash, sc(1.6, 0.5), 'ease-out']];
    p.hops.forEach(function (h, i) {
      move.push([h.at, at(D), UP], [h.at + h.dur / 2, at(D - h.h), DOWN], [h.at + h.dur, at(D)]);
      var land = i ? sc(1.15, 0.85) : sc(1.3, 0.7);
      form.push([h.at + Math.min(60, h.dur * 0.3), sc(0.9, 1.15)], [h.at + h.dur * 0.5, sc(1, 1)],
        [h.at + h.dur, sc(1, 1)], [h.at + h.dur + 18, land, 'ease-out'], [h.at + h.dur + p.land, sc(1, 1)]);
    });
    if (!p.hops.length) form.push([p.impact + p.squash + 80, sc(1, 1)]);
    var whole = p.dock + p.settle;
    move.push([p.whoosh, at(D), 'cubic-bezier(.65,0,.35,1)'], [p.dock, at(0)], [whole, at(0)]);
    form.push([p.whoosh, sc(1, 1)], [p.whoosh, sc(1, 1, true), 'cubic-bezier(.45,0,.55,1)'],
      [p.whoosh + p.home * 0.5, sc(0.85, p.homeStretch, true)], [p.dock, sc(1.2, 0.75, true), 'ease-out'], [whole, sc(1, 1, true)]);
    r.add(L.pill.animate(keyed(move, whole), { duration: whole }));
    r.add(L.pill.animate(keyed(form, whole), { duration: whole }));

    // The valve opens, and closes as the capsule docks; then the bowl blinks.
    var close = p.dock - 40;
    r.add(mark.animate(keyed([[0, { rotate: '0deg' }, VALVE], [p.valve, { rotate: '90deg' }], [close, { rotate: '90deg' }, VALVE],
      [close + p.valve, { rotate: '0deg' }]], close + p.valve), { duration: close + p.valve }));
    var bowl = mark.querySelectorAll('path')[1];
    if (bowl) {
      r.add(bowl.animate([{ scale: '1 1', easing: 'ease-in' }, { scale: '1 0.1', offset: 0.4, easing: 'ease-out' }, { scale: '1 1' }],
        { duration: 180, delay: p.blink }));
    }

    // Each label the capsule passes rattles as it crosses its dot (14px
    // down the station, app.css).
    var y0 = c.top + c.height / 2;
    var folded = document.documentElement.classList.contains('tube-fold');
    Array.prototype.forEach.call(navEl.querySelectorAll('[data-station]'), function (st) {
      var share = D > 0 ? (st.getBoundingClientRect().top + 14 - y0) / D : 0;
      if (!(share > 0.02 && share <= 1)) return;
      var when = p.valve + p.fall * tube.fallTime(share);
      var labels = st.matches('.q') ? st.querySelectorAll(':scope > a') : st.querySelectorAll(folded ? ':scope > kbd, :scope > .ico' : ':scope > kbd, :scope > .nm');
      Array.prototype.forEach.call(labels, function (lab) {
        r.add(lab.animate([{ left: '0px', easing: 'ease-out' }, { left: '1.5px', offset: 0.3, easing: 'ease-in-out' },
          { left: '-0.5px', offset: 0.65, easing: 'ease-in-out' }, { left: '0px' }], { duration: 160, delay: when }));
      });
    });

    // Impact: the dust puffs out sideways from the capsule's foot.
    r.at(p.impact, function () {
      var x = L.x + c.width / 2, y = floor - t.top - navEl.clientTop - 2;
      [[-1, 10, 12], [-1, 32, 8], [1, 14, 11], [1, 30, 9]].forEach(function (d) {
        var a = d[1] * Math.PI / 180, s = el('span', 'dust');
        s.style.left = (x + d[0] * 3) + 'px';
        s.style.top = y + 'px';
        L.layer.appendChild(s);
        r.add(s.animate([
          { translate: '0px 0px', scale: '1', easing: 'cubic-bezier(.2,.8,.3,1)' },
          { translate: (d[0] * Math.cos(a) * d[2]).toFixed(1) + 'px ' + (-Math.sin(a) * d[2]).toFixed(1) + 'px', scale: '0.5' },
        ], { duration: 350 }));
        r.add(s.animate([{ opacity: 1 }, { opacity: 0.85, offset: 0.45 }, { opacity: 0 }], { duration: 350, fill: 'forwards' }));
      });
    });
    r.at(p.valve, function () { navEl.classList.add('away'); });
    r.at(p.dock, function () { navEl.classList.remove('away'); });
    r.at(whole, function () { navEl.classList.remove('egging'); L.layer.remove(); });
    r.at(p.end, r.stop);
    return r.stop;
  }

  // The cork: the older egg (the approved mock's timings). The capsule
  // winds down, shoots up out through the mark, which wobbles as it goes
  // and pulses, and drops back onto its station with a bounce.
  function cork(cap, mark) {
    var L = eggLayer(cap);
    var top = -Math.round(L.c.top - L.t.top) - 30;
    var dur = 1150;
    var r = eggRun('cork', function () { L.layer.remove(); });
    navEl.classList.add('away', 'egging');
    r.add(L.pill.animate([
      { transform: 'translateY(0) scaleY(1)', easing: 'cubic-bezier(.2,.8,.3,1)' },
      { transform: 'translateY(6px) scaleY(0.6)', offset: 0.12, easing: 'cubic-bezier(.6,0,1,.6)' },
      { transform: 'translateY(' + top + 'px) scaleY(4.5)', offset: 0.38 },
      { transform: 'translateY(' + top + 'px) scaleY(4.5)', offset: 0.55, easing: 'cubic-bezier(.3,0,.6,1)' },
      { transform: 'translateY(5px) scaleY(1.6)', offset: 0.84, easing: 'ease-out' },
      { transform: 'translateY(0) scaleY(0.8)', offset: 0.92 },
      { transform: 'translateY(0) scaleY(1)' },
    ], { duration: dur }));
    r.add(mark.animate([
      { rotate: '0deg' }, { rotate: '8deg', offset: 0.22 }, { rotate: '-8deg', offset: 0.55 }, { rotate: '3deg', offset: 0.82 }, { rotate: '0deg' },
    ], { duration: 420, delay: dur * 0.14, easing: 'ease-in-out' }));
    r.at(dur * 0.3, function () {
      var accent = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || 'currentColor';
      r.add(mark.animate([
        { transform: 'scale(1)' },
        { transform: 'scale(1.2)', filter: 'drop-shadow(0 0 5px ' + accent + ')', offset: 0.4 },
        { transform: 'scale(1)' },
      ], { duration: 380, easing: 'cubic-bezier(.3,.7,.3,1)' }));
    });
    r.at(dur * 0.88, function () { navEl.classList.remove('away'); });
    r.at(dur, r.stop);
    return r.stop;
  }

  // ---- key bar: hints -----------------------------------------------------
  // A hint whose key has been used LEARNED times (tube.js) steps aside;
  // ? always stays, and the ? overlay brings them back. Counts live in
  // localStorage, per pane and hint (base.html data-learn: its keys).
  var LEARN_KEY = 'pneu:hints';
  var learnCounts = tube ? tube.parseCounts(local(function (s) { return s.getItem(LEARN_KEY); })) : {};
  var keybarEl = document.getElementById('keybar');

  function hintId(h) { return h.parentNode.dataset.for + ':' + h.dataset.learn; }

  function applyLearned() {
    if (!keybarEl || !tube) return;
    Array.prototype.forEach.call(keybarEl.querySelectorAll('.keys .h[data-learn]'), function (h) {
      h.classList.toggle('learned', (learnCounts[hintId(h)] || 0) >= tube.LEARNED);
    });
  }

  function learnedCount() {
    return Object.keys(learnCounts).filter(function (k) { return learnCounts[k] >= (tube ? tube.LEARNED : 3); }).length;
  }

  // learnKey counts key in pane kind's hints.
  function learnKey(kind, key) {
    if (!keybarEl || !tube || !kind) return;
    var hints = keybarEl.querySelectorAll('.keys[data-for="' + kind + '"] .h[data-learn]');
    for (var i = 0; i < hints.length; i++) {
      if (hints[i].dataset.learn.split(' ').indexOf(key) < 0) continue;
      var id = hintId(hints[i]);
      if ((learnCounts[id] || 0) >= tube.LEARNED) return;
      if (tube.learn(learnCounts, id)) hints[i].classList.add('learned');
      local(function (s) { s.setItem(LEARN_KEY, JSON.stringify(learnCounts)); });
      return;
    }
  }

  function resetHints() {
    learnCounts = {};
    local(function (s) { s.removeItem(LEARN_KEY); });
    applyLearned();
  }

  applyLearned();
  // Transitions only after the first frames: a hint learned before this
  // page is just absent.
  if (keybarEl) requestAnimationFrame(function () { requestAnimationFrame(function () { keybarEl.classList.add('settled'); }); });

  // ---- the pager row --------------------------------------------------------
  // Every list's top row (list.html .pager), empty on an unpaged one so
  // the rows sit in the same place. A paged list's: < newer and older >,
  // the page's dates from its first and last rows ("Sep 23 – Aug 14"), and
  // a timeline from now back to the view's oldest message (data-oldest)
  // with this page's stretch and the cursor's dot on it (tube.js span,
  // timeline). It follows the rows: a removal or an undo that changes the
  // first or last row changes the span, and the dot follows the cursor.

  // rowISO is a row's date as the server rendered it (RFC 3339, its zone).
  function rowISO(el) {
    var t = el && el.querySelector('time[datetime]');
    return t ? t.getAttribute('datetime') : null;
  }

  function updatePager() {
    var root = L.root, pg = root && root.querySelector(':scope > nav.pager');
    if (!pg || !tube) return;
    var n = L.items.length;
    var newest = n ? rowISO(L.items[0]) : null, oldest = n ? rowISO(L.items[n - 1]) : null;
    if (sectioned()) {
      var ends = tri.spanEnds(L.items.map(rowISO));
      newest = ends.newest;
      oldest = ends.oldest;
    }
    var now = Date.now();
    var when = pg.querySelector('.pspan');
    if (when) when.textContent = tube.span(newest, oldest, now);
    var tl = pg.querySelector('.tl');
    if (!tl) return;
    var p = tube.timeline(now, root.dataset.oldest, newest, oldest, L.sel >= 0 ? rowISO(L.items[L.sel]) : null);
    tl.hidden = !p;
    if (!p) return;
    var seg = tl.querySelector('.pseg'), dot = tl.querySelector('.pdot'), end = tl.querySelector('.tend');
    if (end) end.textContent = String(p.year);
    if (seg) { seg.style.left = p.seg.left + '%'; seg.style.width = 'max(4px, ' + p.seg.width + '%)'; }
    if (dot) {
      dot.hidden = p.dot === null;
      if (p.dot !== null) dot.style.left = p.dot + '%';
    }
  }

  // ---- thread page --------------------------------------------------------

  function loadMailFrame() {
    // mailframe.js is its own file so the hostile harness can load exactly
    // this code; fetch it here if the page didn't include it, after the
    // trackers table it checks as it loads (trackers.js).
    if (Pneu.renderMailFrame) return Promise.resolve();
    var load = function (src) {
      return new Promise(function (resolve, reject) {
        var s = document.createElement('script');
        s.src = src;
        s.onload = resolve;
        s.onerror = reject;
        document.head.appendChild(s);
      });
    };
    return (Pneu.trackers ? Promise.resolve() : load('/static/trackers.js')).then(function () {
      return load('/static/mailframe.js');
    });
  }

  function note(container, text) {
    var p = document.createElement('p');
    p.className = 'note';
    p.textContent = text;
    container.appendChild(p);
  }

  // surfaceHex is the card's resolved background as #rrggbb, so a themed
  // mail body paints the surface it sits on (--raised is a color-mix, which
  // mailframe.js's hex-only theme check would refuse). A canvas does the
  // color-space conversion; null (then --bg) if anything is off.
  var surfaceCtx = null;
  function surfaceHex(el) {
    try {
      var c = getComputedStyle(el).backgroundColor;
      if (!surfaceCtx) {
        var cv = document.createElement('canvas');
        cv.width = cv.height = 1;
        surfaceCtx = cv.getContext('2d', { willReadFrequently: true });
      }
      surfaceCtx.clearRect(0, 0, 1, 1);
      surfaceCtx.fillStyle = '#000';
      surfaceCtx.fillStyle = c;
      surfaceCtx.fillRect(0, 0, 1, 1);
      var d = surfaceCtx.getImageData(0, 0, 1, 1).data;
      return d[3] === 255 ? tri.rgbHex(d[0], d[1], d[2]) : null;
    } catch (e) { return null; }
  }

  // frameTheme is the app's colors as of now, for a mail that declares none
  // (mailframe.js validates them and falls back to a light sheet).
  function frameTheme(article) {
    var cs = getComputedStyle(document.documentElement);
    return {
      bg: surfaceHex(article) || cs.getPropertyValue('--bg').trim(), fg: cs.getPropertyValue('--fg').trim(),
      accent: cs.getPropertyValue('--accent').trim(), scheme: cs.colorScheme,
    };
  }

  // paintMail renders mail (renderBody's stash) into its frame, creating it
  // the first time, with the current theme. The frame's keys carry its
  // message's identity (docs/actions.md "Which message"): an action typed
  // inside it acts on this message, whatever the cursor says. Replacing the
  // frame's document cancels an action bound to it.
  function paintMail(article, mail) {
    if (mail.frame && Pneu.actions) Pneu.actions.cancelFor(article);
    if (mail.frame && Pneu.attn) Pneu.attn.cancelFor(article);
    var ident = identity(article);
    var built = Pneu.renderMailFrame(mail.html, mail.cids, origin, {
      frame: mail.frame || undefined, partBase: mail.partBase,
      onKeydown: function (e) { onKey(e, ident); }, onKeyup: actionKeyup,
      images: mail.images, imgBase: mail.gen ? Pneu.mailImages.imgBaseOf(mail.images, mail.gen) : '',
      theme: frameTheme(article),
      fold: mail.fold, quotesOpen: mail.quotesOpen,
    });
    mail.frame = built.frame;
    mail.unmapped = built.unmapped;
    mail.colors = built.colors;
    // A declared action is the chip; without one, the button heuristic
    // guesses once the new document has laid out (its load, below).
    mail.declared = built.action;
    setGuess(article, mail, null);
    setChip(article, built.action);
    setBlocked(article, built);
    if (!mail.onLoad) {
      mail.onLoad = function () {
        // The fold's state outlives a repaint (theme, images). toggle
        // doesn't bubble; a capturing listener still sees it.
        var doc = mail.frame.contentDocument;
        if (doc) doc.addEventListener('toggle', function (e) {
          if (e.target.classList && e.target.classList.contains('pneu-qfold')) mail.quotesOpen = e.target.open;
        }, true);
        if (doc && B) besideDrags(doc);
        if (!mail.declared) guessLink(article, mail);
      };
      mail.frame.addEventListener('load', mail.onLoad);
    }
    return built;
  }

  // guessLink runs the button heuristic (actions.js guess) on mail's laid
  // out frame and shows its pick, if any, as a chip marked as a guess, with
  // the link highlighted over the frame (the cursor message's only, by
  // app.css). A frame with no layout yet (its message collapsed before it
  // loaded) is tried again when the message expands. Not on the phone, as
  // setChip.
  function guessLink(article, mail) {
    if (phone || !Pneu.actions || !Pneu.actions.guess || mail.declared || !mail.frame) return;
    var g = Pneu.actions.guess(mail.frame);
    mail.guessPending = !g.layout;
    setGuess(article, mail, g.action);
    setChip(article, g.action);
  }

  // guessText: a text body has no frame to lay out, so its guess
  // (actions.js textGuess) is made from the server's markup as the thread
  // renders. Its link is marked in place (data-pick; app.css shows it on
  // the cursor message only). Not on the phone, as setChip.
  function guessText(article) {
    if (phone) return;
    var pre = article.querySelector(':scope > .body[data-kind=text] > pre');
    if (!pre || !Pneu.actions || !Pneu.actions.textGuess) return;
    Array.prototype.forEach.call(pre.querySelectorAll('a[data-pick]'), function (a) { a.removeAttribute('data-pick'); });
    var g = null;
    try { g = Pneu.actions.textGuess(pre); } catch (e) { g = null; }
    if (g) g.guess.anchor.setAttribute('data-pick', '');
    setChip(article, g);
  }

  // setGuess replaces the highlight of mail's guessed link.
  function setGuess(article, mail, action) {
    if (mail.mark) { mail.mark.stop(); mail.mark = null; }
    var div = article.querySelector('.body[data-kind=html]');
    if (action && action.guess && div) {
      try { mail.mark = Pneu.actions.mark(div, mail.frame, action.guess.anchor, action.guess); } catch (e) { mail.mark = null; }
    }
  }

  function mailOf(article) {
    var div = article && article.querySelector('.body[data-kind=html]');
    return div && div.__mail;
  }

  // syncMark: article's highlight may have started or stopped showing (the
  // cursor, a collapse); its re-validation timer runs only while it shows.
  function syncMark(article) {
    var m = mailOf(article);
    if (m && m.mark) m.mark.sync();
  }

  // syncKeybar shows the thread bar's contextual keys, each only when its
  // key has something to act on: o while the cursor message is expanded
  // with a chip, f while the thread has an attachment the viewer opens (f
  // falls back to the thread's first), X while the cursor message has a
  // List-Unsubscribe header (the server's data-unsub), m in either bar
  // while its row or thread is sorted (data-attn).
  function syncKeybar() {
    var bar = document.getElementById('keybar');
    if (!bar) return;
    var a = T.items && T.items[T.sel];
    var row = L.items && L.items[L.sel];
    var show = {
      o: !!(a && !a.classList.contains('collapsed') && a.querySelector(':scope > header > .cta')),
      f: !!(T.root && T.root.querySelector('.attachments a[data-view]')),
      X: !!(a && a.hasAttribute('data-unsub')),
    };
    Object.keys(show).forEach(function (k) {
      Array.prototype.forEach.call(bar.querySelectorAll('[data-for="thread"] [data-ctx="' + k + '"], [data-for="beside"] [data-ctx="' + k + '"]'), function (el) { el.hidden = !show[k]; });
    });
    var lm = bar.querySelector('[data-for="list"] [data-ctx="m"]'), tm = bar.querySelector('[data-for="thread"] [data-ctx="m"]');
    if (lm) lm.hidden = !(row && row.dataset.attn);
    if (tm) tm.hidden = !(T.root && T.root.dataset.attn);
  }

  // setChip puts the message's action in its header as the o chip, or
  // takes an old one away: the declared one (mailframe.js, from its
  // JSON-LD), or a guess (guessLink). Never on the phone: the chip is o's
  // preview, and there a tap on the link in the body does it.
  function setChip(article, action) {
    if (phone) return;
    var header = article.querySelector(':scope > header');
    if (!header || !Pneu.actions) return;
    var old = header.querySelector(':scope > .cta');
    if (old) old.remove();
    var c = action ? Pneu.actions.chip(action, function () { openChip(article, null); }) : null;
    if (c) header.insertBefore(c, header.querySelector(':scope > .blocked'));
    syncKeybar();
  }

  // setBlocked puts what mailframe.js removed from the body (its blocked
  // list) in the header, after the o chip, or takes an old note away; a
  // body that dropped only unnamed images gets none (blockedChip).
  // Held mail (spam, trash) shows it too: it says what the message carries.
  // Not on the phone: nothing there to act on (docs/trackers.md step 2).
  function setBlocked(article, built) {
    if (phone) return;
    var header = article.querySelector(':scope > header');
    if (!header || !Pneu.actions || !Pneu.actions.blockedChip) return;
    var old = header.querySelector(':scope > .blocked');
    if (old) old.remove();
    var c = Pneu.actions.blockedChip(built.blocked, built.blockedMore, built.blockedNamed);
    if (c) header.appendChild(c);
  }

  // rethemeFrames repaints every loaded body in the new theme's colors. A
  // mail with colors of its own is a light sheet whatever the theme: skipped.
  function rethemeFrames() {
    Array.prototype.forEach.call(document.querySelectorAll('.body[data-kind=html]'), function (div) {
      var m = div.__mail;
      var a = div.closest('article');
      if (m && m.frame && !m.colors && a) paintMail(a, m);
    });
  }

  // reloadTheme: the desktop switched themes (SSE `theme`). A new link with a
  // fresh URL fetches the sheet; the old one goes once it has loaded, so
  // nothing flashes unstyled, then the frames follow.
  var themeSeq = 0;
  function reloadTheme() {
    var seq = ++themeSeq;
    var olds = document.querySelectorAll('link[rel=stylesheet][href^="/theme.css"]');
    var link = document.createElement('link');
    link.rel = 'stylesheet';
    link.href = '/theme.css?v=' + Date.now();
    link.addEventListener('load', function () {
      if (seq !== themeSeq) { link.remove(); return; }
      Array.prototype.forEach.call(document.querySelectorAll('link[rel=stylesheet][href^="/theme.css"]'), function (l) {
        if (l !== link) l.remove();
      });
      rethemeFrames();
    });
    link.addEventListener('error', function () { link.remove(); });
    var last = olds[olds.length - 1];
    if (last) last.after(link);
    else document.head.appendChild(link);
  }

  // renderBody loads an HTML body into its frame. The fetch is tied to the
  // thread instance (T.abort), so replacing the pane drops the old loads.
  function renderBody(article) {
    var div = article.querySelector('.body[data-kind=html]');
    if (!div || div.dataset.state) return;
    div.dataset.state = 'loading';
    var signal = T.abort ? T.abort.signal : undefined;
    var account = article.dataset.account || (T.root && T.root.dataset.account);
    Promise.all([
      loadMailFrame(),
      fetchBody(div, signal),
    ]).then(function (r) {
      var data = r[1];
      if (!div.isConnected) return; // the pane moved on
      if (!data) { div.dataset.state = 'empty'; return; }
      // This message's own part prefix, byte-for-byte what read.go puts in
      // the cids map (url.PathEscape; data-msgid already carries it escaped).
      // mailframe.js narrows img-src to it, and names no part at all if
      // it is malformed.
      var partBase = '/part/' + encodeURIComponent(account) +
        '/' + article.dataset.msgid + '/';
      // The div keeps what it takes to paint the frame again: the image
      // map growing, and a theme change (rethemeFrames).
      var mail = div.__mail = {
        html: '', cids: {}, partBase: partBase, frame: null, colors: false,
        fold: 'fold' in div.dataset, quotesOpen: !!div.__quotesOpen, signal: signal,
      };
      takeBody(mail, data);
      paintMail(article, mail);
      div.appendChild(mail.frame);
      div.dataset.state = 'done';
      startImages(article, div, mail);
    }).catch(function (err) {
      if (signal && signal.aborted) return;
      div.dataset.state = 'error';
      note(div, 'Could not load this message: ' + err.message);
    });
  }

  // fetchBody is /body's answer for div's message, or null for a message
  // with no HTML part.
  function fetchBody(div, signal) {
    return fetch(div.dataset.bodyUrl, { credentials: 'same-origin', headers: { Accept: 'application/json' }, signal: signal }).then(function (res) {
      if (res.status === 404) return null; // no HTML part: leave the div empty
      if (!res.ok) throw new Error('HTTP ' + res.status);
      return res.json();
    });
  }

  // ---- the frame's images (docs/trackers.md, 4c: "The page") ---------------
  // /body with an image store, on the desk and the phone alike, carries
  // the frame's generation, its state, and two maps: images (URL → its
  // /img path) and failed (URL → final or retry). mailframe.js maps what
  // it can and lists the rest (unmapped). The page asks by itself, with
  // auto, for legacy, evicted and pending frames, and never on a page
  // rendered held (spam, trash); for pending the server starts nothing and
  // the ask only joins the prefetch pass's fetches in flight (docs/
  // trackers.md 4d). Otherwise the control asks on a click. A /body with no
  // gen (a server with no store) paints with no image base and asks for
  // nothing.
  var GEN_HEX = /^[0-9a-f]{64}$/;
  function plainMap(v) {
    return v !== null && typeof v === 'object' && !Array.isArray(v) ? v : {};
  }
  // takeBody puts /body's answer into mail.
  function takeBody(mail, data) {
    mail.html = data.html || '';
    mail.cids = data.cids || {};
    mail.gen = typeof data.gen === 'string' && GEN_HEX.test(data.gen) ? data.gen : '';
    mail.state = mail.gen && typeof data.state === 'string' ? data.state : '';
    mail.images = mail.gen ? plainMap(data.images) : {};
    mail.failed = mail.gen ? plainMap(data.failed) : {};
    mail.hold = data.hold === true;
  }

  // imgPost is the POST /img path for div's message: its body URL's, whose
  // account and Message-ID the server escaped.
  function imgPost(bodyUrl) {
    var u = String(bodyUrl || '');
    return u.indexOf('/body/') === 0 ? '/img/' + u.slice(6) : null;
  }

  // askImages POSTs urls for one frame, in batches; while an answer says
  // more, the same batch is asked again, without retry, at most five
  // times. ask: {gen, part, auto, retry}; a gen learnt from an answer goes
  // on the next request. Resolves {gen, images, failed}, the generation's
  // whole maps as last answered, with every final failure an earlier
  // answer gave (keepFinal: one answered unrecorded is in only its own
  // answer), or rejects; a 409 rejects with conflict. A rejection after
  // an answer carries the same as got, as of the last answer, so a final
  // failure one batch gave isn't lost to a later batch's. A batch's bound
  // is of the whole request, its envelope at its largest.
  var IMG_REASKS = 5, GEN_SIZED = new Array(65).join('0');
  function askImages(path, ask, urls, signal) {
    var got = { gen: ask.gen || '', images: null, failed: null };
    var one = function (batch, n) {
      var body = { urls: batch };
      if (got.gen) body.gen = got.gen;
      if (typeof ask.part === 'number') body.part = ask.part;
      if (ask.auto) body.auto = true;
      if (ask.retry && n === 0) body.retry = true;
      return fetch(path, {
        method: 'POST', credentials: 'same-origin', signal: signal, body: JSON.stringify(body),
        headers: writeHeaders({ Accept: 'application/json', 'Content-Type': 'application/json' }),
      }).then(function (res) {
        if (res.status === 409) {
          var e = new Error('the message changed');
          e.conflict = true;
          throw e;
        }
        if (!res.ok) throw new Error('HTTP ' + res.status);
        return res.json();
      }).then(function (a) {
        if (!a || typeof a.gen !== 'string' || !GEN_HEX.test(a.gen) || (got.gen && a.gen !== got.gen)) throw new Error('a malformed answer');
        got.gen = a.gen;
        got.images = plainMap(a.images);
        got.failed = Pneu.mailImages.keepFinal(got.failed, plainMap(a.failed), got.images);
        if (a.more === true && n < IMG_REASKS) return one(batch, n + 1);
      });
    };
    var envelope = { gen: GEN_SIZED, auto: true, retry: true };
    if (typeof ask.part === 'number') envelope.part = ask.part;
    return Pneu.mailImages.imageBatches(urls, envelope).reduce(function (p, batch) {
      return p.then(function () { return one(batch, 0); });
    }, Promise.resolve()).then(function () { return got; }, function (err) {
      if (got.failed && err !== null && typeof err === 'object') err.got = got;
      throw err;
    });
  }
  Pneu.askImages = askImages; // viewer.js

  // grew: whether next maps a URL prev doesn't.
  function grew(prev, next) {
    return Object.keys(next).some(function (u) { return !Object.prototype.hasOwnProperty.call(prev, u); });
  }

  // startImages: the automatic ask, or the control. recovered: this is
  // the ask again after a 409. For pending the ask is a bounded join
  // (askImages' five asks while more), after which the control shows
  // what is left.
  function startImages(article, div, mail, recovered) {
    if (!mail.gen) return;
    var held = div.dataset.remoteImages === 'click' || mail.hold || mail.state === 'held';
    if (!held && (mail.state === 'legacy' || mail.state === 'evicted' || mail.state === 'pending')) loadImages(article, div, mail, true, recovered);
    else syncImageControl(article, div, mail);
  }

  // syncImageControl shows "Load N images" for what a click would ask for
  // (unmapped less those failed for good), or takes it away.
  function syncImageControl(article, div, mail) {
    var btn = div.querySelector(':scope > button.remote-images');
    var n = mail.gen && !mail.asking ? Pneu.mailImages.imagesToAsk(mail.unmapped, mail.failed, false).length : 0;
    if (!n || !div.isConnected) {
      if (btn) btn.remove();
      return;
    }
    if (!btn) {
      btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'remote-images';
      btn.addEventListener('click', function () { loadImages(article, div, mail, false); });
      div.insertBefore(btn, mail.frame && mail.frame.parentNode === div ? mail.frame : null);
    }
    btn.textContent = Pneu.mailImages.imagesLabel(n);
  }

  // loadImages asks for the frame's images (auto: by itself, for those with
  // no entry in failed; else a click, for every counted one, with retry),
  // then paints once more if the map grew. A final failure an answer gave
  // stays known for the generation (keepFinal), across asks and paints,
  // and what the batches before a failed one answered is taken as an
  // answer. A 409 (the body's generation moved) fetches /body again and
  // asks again from it, once an action (recovered: this is that ask): a
  // second 409 leaves the control, and a click on it starts again.
  function loadImages(article, div, mail, auto, recovered) {
    if (mail.asking || !mail.gen) return;
    var urls = Pneu.mailImages.imagesToAsk(mail.unmapped, mail.failed, auto);
    var path = imgPost(div.dataset.bodyUrl);
    if (!urls.length || !path) { syncImageControl(article, div, mail); return; }
    var run = mail.asking = {};
    syncImageControl(article, div, mail);
    var signal = mail.signal;
    var take = function (got) {
      var more = grew(mail.images, got.images);
      mail.images = got.images;
      mail.failed = Pneu.mailImages.keepFinal(mail.failed, got.failed, got.images);
      if (more) paintMail(article, mail);
    };
    askImages(path, { gen: mail.gen, auto: auto, retry: !auto }, urls, signal).then(function (got) {
      if (!div.isConnected || div.__mail !== mail) return;
      take(got);
    }, function (err) {
      if ((signal && signal.aborted) || !div.isConnected || div.__mail !== mail) return null;
      if (!err.conflict) {
        if (err.got && err.got.gen === mail.gen) take(err.got);
        return null;
      }
      if (recovered) return null;
      return fetchBody(div, signal).then(function (data) {
        if (!data || !div.isConnected || div.__mail !== mail) return;
        takeBody(mail, data);
        paintMail(article, mail);
        mail.asking = null;
        if (auto) startImages(article, div, mail, true);
        else loadImages(article, div, mail, false, true);
      });
    }).catch(function () { /* the control stays for another click */ }).then(function () {
      if (mail.asking !== run) return;
      mail.asking = null;
      syncImageControl(article, div, mail);
    });
  }

  function toggle(article) {
    article.classList.toggle('collapsed');
    syncMark(article);
    syncKeybar();
    if (article.classList.contains('collapsed')) return;
    renderBody(article);
    var div = article.querySelector('.body[data-kind=html]'), m = div && div.__mail;
    if (m && m.guessPending) guessLink(article, m);
  }

  // quoteFolds are article's folded trailing quotes (textbody.go renderText,
  // mailframe.js foldQuote): in its <pre>, or in its frame.
  function quoteFolds(article) {
    var got = Array.prototype.slice.call(article.querySelectorAll('.body[data-kind=text] details.qfold'));
    var m = mailOf(article), doc = m && m.frame && m.frame.contentDocument;
    if (doc) got = got.concat(Array.prototype.slice.call(doc.querySelectorAll('details.pneu-qfold')));
    return got;
  }

  // toggleQuotes (.) opens the cursor message's quote folds, or closes them
  // when all are open. A collapsed message expands first.
  function toggleQuotes() {
    var a = cur(T);
    if (!a) return;
    if (a.classList.contains('collapsed')) toggle(a);
    var folds = quoteFolds(a);
    if (!folds.length) { flash('No quoted text folded'); return; }
    var open = folds.some(function (d) { return !d.open; });
    folds.forEach(function (d) { d.open = open; });
    var m = mailOf(a);
    if (m) m.quotesOpen = open;
  }

  // articleSig is a message's markup as the server sent it, less what
  // changes without its content changing: the class (read, flagged, and
  // the page's own collapsed and selected), its "2 of 3", and its time's
  // words (the phone's gain the day at midnight; datetime stays). Taken
  // before the page adds anything to the article (initThread, patchThread).
  function articleSig(a) {
    var c = a.cloneNode(true);
    c.removeAttribute('class');
    var pos = c.querySelector(':scope > header > .pos');
    if (pos) pos.remove();
    var time = c.querySelector(':scope > header > time');
    if (time) time.textContent = '';
    return c.outerHTML;
  }

  function initArticle(a) {
    if (!a.classList.contains('collapsed')) renderBody(a);
    guessText(a);
    var header = a.querySelector('header');
    if (header) header.addEventListener('click', function (e) {
      if (e.target.closest('a, button')) return;
      select(T, T.items.indexOf(a), false);
      toggle(a);
    });
  }

  // initThread drives root: the page's own thread, or one fetched into the
  // right pane. The previous instance's body loads are aborted; its
  // listeners went with its element.
  function initThread(root) {
    cancelActions(); // the thread re-renders
    if (Pneu.attn) Pneu.attn.cancelFor(T.root);
    // The previous thread's highlights go with it, timers and all.
    (T.items || []).forEach(function (a) {
      if (root.contains(a)) return;
      var m = mailOf(a);
      if (m && m.mark) { m.mark.stop(); m.mark = null; }
    });
    if (T.abort) T.abort.abort();
    T.abort = window.AbortController ? new AbortController() : null;
    T.root = root;
    T.items = Array.prototype.slice.call(root.querySelectorAll('article.message'));
    T.items.forEach(function (a) { a.__sig = articleSig(a); }); // before anything is added to them
    T.sel = -1;
    leaving = false;
    root.addEventListener('click', function (e) {
      var link = e.target.closest('.attachments a[data-view]');
      if (!link || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
      if (openViewer(link)) e.preventDefault();
    });
    T.items.forEach(initArticle);
    attnMark(root);
    watchHere(root);
    var first = root.querySelector('article.message.unread');
    var i = first ? T.items.indexOf(first) : T.items.length - 1;
    if (T.items[i] && T.items[i].classList.contains('collapsed')) toggle(T.items[i]);
    select(T, i);
    if (activeKind() === 'thread' && !root.contains(document.activeElement)) root.focus({ preventScroll: true });
  }

  // u / Esc: in the split, hand the keys back to the list and keep the pane.
  function backToList() {
    if (split && L.root) { setFocus('list'); return; }
    if (touch) { leave(); return; }
    var f = from();
    location.href = f && f.here ? f.list : storedView();
  }

  // ---- pane switching (h, l, Tab) -----------------------------------------
  // l is Enter on the cursor row (open, history, read-on-open), or just the
  // keys when the pane already shows that thread; h is u. Narrow, they
  // navigate the same way Enter and u do. Maximized, they swap which pane
  // fills the window instead.

  function toPane(kind) {
    var now = activeKind();
    if (!now || kind === now) return;
    if (maxed) {
      if (kind === 'thread' ? !T.root : !L.root) return;
      setPrimary(kind);
      setFocus(kind);
      return;
    }
    if (kind === 'list') { backToList(); return; }
    if (split && T.root && !cur(L)) { setFocus('thread'); return; }
    openRow();
  }

  function cycle(dir) { toPane(tri.cycle(activeKind(), dir)); }

  // + maximizes the active pane: the narrow layout, showing that pane, until
  // + again or the window crosses the split width. body.maxed puts a marker
  // in the footer.
  var maxed = false;
  var applySplit = null; // initSplit's apply()

  function toggleMax() {
    if (!applySplit) return;
    if (maxed) {
      var k = activeKind();
      maxed = false;
      body.classList.remove('maxed');
      setPrimary(tri.pathKind(location.pathname + location.search) || primary);
      applySplit();
      if (split && k) setFocus(k);
      return;
    }
    if (!split) return;
    var active = activeKind();
    maxed = true;
    body.classList.add('maxed');
    applySplit();
    setPrimary(active);
  }

  // ---- split pane ---------------------------------------------------------

  var showSeq = 0;
  var listSeq = 0;

  // fetchMain GETs one of our own pages and returns its main.<kind>, adopted
  // into this document, and its title. Server-rendered app markup only: mail
  // HTML never appears in it (bodies load into frames by renderBody).
  function fetchMain(url, kind) {
    return fetch(url, {
      credentials: 'same-origin',
      cache: 'no-store',
      headers: { Accept: 'text/html', 'X-Pneu-Pane': '1' },
    }).then(function (res) {
      if (!res.ok) throw new Error('HTTP ' + res.status);
      return res.text();
    }).then(function (html) {
      var doc = new DOMParser().parseFromString(html, 'text/html');
      var main = doc.querySelector('main.' + kind);
      if (!main) throw new Error('no ' + kind + ' in the page');
      return { main: document.adoptNode(main), title: doc.title, label: pageLabel(doc) };
    });
  }

  // inPane: row's thread is what the pane holds now.
  function inPane(row) {
    return !!(row && T.root && T.root.dataset.thread === row.dataset.thread && T.root.dataset.account === row.dataset.account);
  }

  // shown: row's thread is what the pane is showing or about to show. While
  // show() is fetching, that's T.pending, not T.root.
  function shown(row) {
    if (!row) return false;
    if (T.pending) return row.dataset.url === T.pending;
    return inPane(row);
  }

  // A key dropped while the pane's thread was removed and the next one
  // loads. On the phone's advance it says nothing: the toast already
  // says what was done, and its Undo stays on it.
  function paneBusy() {
    if (advancing) return true;
    if (!leaving) return false;
    flash('Loading the next thread…');
    return true;
  }

  // noRead: threads marked unread (U on the row) while the pane was opening
  // them (auto-advance after a removal lands asynchronously); that open's
  // read is skipped so it can't undo the U. An explicit open clears it.
  var noRead = {};
  function rowId(account, thread) { return account + ' ' + thread; }

  // setURL: an open pushes an entry (Back returns to what was there); the
  // pane moving on by itself (auto-advance, emptied pane) replaces it.
  function setURL(url, push) {
    var op = tri.historyOp(location.pathname + location.search, url, push);
    // view: the list this entry's thread was shown beside, for a reload.
    var st = withSearchFrom({ view: L.root ? L.url : undefined });
    if (op === 'push') history.pushState(st, '', url);
    else if (op === 'replace') history.replaceState(keepFrom(st, url), '', url);
    setPrimary(tri.pathKind(url));
  }

  // keepFrom adds to st, which takes the place of this entry's state, the
  // list the entry was opened from (claimOpened): the one before it is
  // still that list, while url is a thread. The threads under it stay with
  // the same thread alone. The desk's entries have neither.
  function keepFrom(st, url) {
    var list = tri.threadPath(url) && openedFrom();
    return list ? Object.assign(st, { fromList: list }, url === location.pathname ? { next: history.state.next } : null) : st;
  }

  // show puts the thread at url into the right pane. opts.history is 'push'
  // (Enter, o, l, Tab, click), 'replace' (auto-advance after a removal, undo
  // re-showing a row) or absent (popstate: the URL is already there);
  // opts.focus moves the keys. The newest call wins.
  function show(url, opts) {
    opts = opts || {};
    var seq = ++showSeq;
    function after() {
      if (opts.history) setURL(url, opts.history === 'push');
      else setPrimary('thread');
      if (opts.focus) setFocus(opts.focus);
    }
    if (T.root && T.url === url) { T.pending = null; leaving = false; after(); return; }
    T.pending = url;
    // A new thread: what the old one had to catch up on is moot, and this
    // fetch starts after every event so far. One arriving before it lands
    // sets need (onView).
    T.need = T.wrote = null;
    fetchMain(url, 'thread').then(function (got) {
      if (seq !== showSeq) return;
      T.pending = null;
      if (!split) { leaving = false; return; } // went narrow meanwhile: the page stays what its URL says
      var dir = T.root ? listDir(T.url, url) : 0;
      if (T.root) T.root.replaceWith(got.main);
      else panes.appendChild(got.main);
      T.url = url;
      T.label = got.label;
      initThread(got.main);
      var id = rowId(got.main.dataset.account, got.main.dataset.thread);
      if (noRead[id]) delete noRead[id];
      else readOnOpen();
      if (got.title) document.title = got.title;
      after();
      if (dir && moving()) mo.slideIn(got.main, dir);
      if (tri.behind(T.label, T.need)) threadChanged();
    }).catch(function (err) {
      if (seq !== showSeq) return;
      T.pending = null;
      // The pane's own thread was removed: don't leave its keys dead.
      if (leaving) { leaving = false; if (split) clearThread(); }
      fail('Open', err);
    });
  }

  // listDir: where the thread at url lies in the list from the one at
  // from: 1 below (or not in it), -1 above.
  function listDir(from, url) {
    var a = -1, b = -1;
    for (var i = 0; i < L.items.length; i++) {
      if (L.items[i].dataset.url === from) a = i;
      if (L.items[i].dataset.url === url) b = i;
    }
    return a >= 0 && b >= 0 && b < a ? -1 : 1;
  }

  // advance opens the cursor row after the open thread was removed; the
  // keys stay where they were.
  function advance() {
    var row = cur(L);
    if (!row || !row.dataset.url) return;
    show(row.dataset.url, { history: 'replace' });
  }

  // closePane: Esc on the list in the split closes the thread pane.
  function closePane() {
    if (split && (T.root || T.pending)) clearThread();
  }

  // clearThread empties the right pane: the URL goes back to the list's.
  function clearThread() {
    cancelActions();
    if (Pneu.attn && T.root) Pneu.attn.cancelFor(T.root);
    showSeq++;
    T.pending = null;
    leaving = false;
    if (T.abort) T.abort.abort();
    if (T.root) T.root.remove();
    T.root = null;
    T.items = [];
    T.sel = -1;
    T.url = null;
    T.label = T.need = T.wrote = null;
    syncKeybar();
    setFocus('list');
    setURL(L.url, false);
    document.title = L.title || 'pneu';
  }

  // loadList (re)fills the list: the split's left pane (the list already
  // there, sync, bfcache, resize, or the remembered view), or in place on
  // its own page. The scroll offset survives a refresh. want is a cursor
  // placement or a function returning one, read when the answer lands.
  // sent (a refresh) is quiet() as of the request: if keys or tag writes
  // moved since, or a finger is on the list, the answer is stale and
  // onStale runs instead.
  function loadList(want, sent, onStale) {
    var url = L.root ? L.url : tri.paneView(history.state, storage(function (s) { return s.getItem(VIEW_KEY); }));
    var seq = ++listSeq, asked = sectionsAsked;
    return fetchMain(url, 'list').then(function (got) {
      if (seq !== listSeq) return;
      if (sent && (tri.refreshStale(sent, quiet()) || touchHolds())) { if (onStale) onStale(); return; }
      if (typeof want === 'function') want = want();
      // A refresh of the same list: rows it didn't have are new mail.
      var before = sent && L.shown && L.shown.url === url ? L.shown.keys : null;
      var sc = split || !L.root ? null : document.scrollingElement;
      var top = sc ? sc.scrollTop : L.root ? L.root.scrollTop : 0;
      if (L.root) L.root.replaceWith(got.main);
      else panes.insertBefore(got.main, panes.firstChild);
      L.url = url;
      L.label = got.label;
      if (got.title) L.title = got.title;
      if (sectionsDone < asked) sectionsDone = asked;
      if (inPlace && !sweeping && !tri.behind(got.label, L.need)) inPlace = false;
      markNav(url);
      initList(got.main, want, false);
      if (sc) sc.scrollTop = top;
      else got.main.scrollTop = top;
      var row = cur(L);
      if (row) rowInView(row);
      if (before && moving()) mo.arrive(L.items, mo.freshRows(before, L.shown.keys), L.sel, L.cursor);
      // Rendered before a change this window has since heard of: again.
      if (tri.behind(L.label, L.need)) reloadWhenQuiet();
      else answerTend();
    }).catch(function (err) {
      if (seq === listSeq) fail('Loading the list', err);
    });
  }

  function quiet() { return { lastKey: lastKey, lastTag: lastTag, inflight: inflight }; }

  // refreshList re-renders the list in place once nothing is happening
  // (SSE sync, bfcache restore, an undo whose row isn't here), and tries
  // again if something happened while it was fetching: the split's, a
  // maximized one (its page's URL may be a thread's), and a sectioned
  // Inbox anywhere while its change waits (sectionsMoved). A list page on
  // its own otherwise reloads (reloadWhenQuiet), and while that reload is
  // coming it takes the change too.
  var refreshTimer = 0;
  function refreshList() {
    clearTimeout(refreshTimer);
    refreshTimer = 0;
    if (!L.root || unsettled()) return;
    if (inPlace && reloadTimer) { clearTimeout(reloadTimer); reloadTimer = 0; }
    if (!split && !maxed && !inPlace && (!sectionsWanted() || (reloadTimer && primary === 'list'))) return;
    if (touchHolds()) { touchDeferred = true; return; }
    var wait = Math.max(lastKey, lastTag) + 2000 - Date.now();
    if (inflight > 0 || sweeping) wait = Math.max(wait, 500);
    if (wait > 0) { refreshTimer = setTimeout(refreshList, wait); return; }
    loadList(cursorWant, quiet(), refreshList);
  }

  function cursorWant() {
    var row = cur(L);
    return { thread: row && row.dataset.thread, account: row && row.dataset.account, index: Math.max(L.sel, 0) };
  }

  // page follows the list's Older (dir 1) or Newer (-1) link: > lands on
  // the first row, < on the last, so k/< and j/> read as one walk. The
  // split swaps the pane (a thread open beside it stays); narrow, the page
  // loads with its cursor stored where initList looks for it.
  function page(dir) {
    return function () {
      var a = L.root && L.root.querySelector(':scope > .pager a[rel=' + (dir > 0 ? 'next' : 'prev') + ']');
      if (!a) {
        var unsorted = dir > 0 && L.root && L.root.dataset.unsorted;
        flash(unsorted ? 'Mail before ' + unsorted + " isn't sorted here: All has it" : dir > 0 ? 'No older mail' : 'No newer mail');
        return;
      }
      var u = new URL(a.href);
      var url = u.pathname + u.search;
      var index = dir > 0 ? 0 : 1e6; // past any last row; restoreIndex clamps
      if (!split) {
        storage(function (s) {
          s.removeItem('pneu:sel:' + url);
          s.removeItem('pneu:sel:' + url + ':a');
          s.setItem('pneu:sel:' + url + ':i', String(index));
        });
        location.assign(url);
        return;
      }
      L.url = url;
      storage(function (s) { s.setItem(VIEW_KEY, url); });
      if (tri.pathKind(location.pathname + location.search) === 'list') setURL(url, true);
      else history.replaceState(keepFrom(withSearchFrom({ view: url }), location.pathname), ''); // the thread's reload shows this page beside it
      loadList({ index: index });
    };
  }

  function threadWant() {
    return T.root ? { thread: T.root.dataset.thread, account: T.root.dataset.account, index: 0 } : null;
  }

  // The split: at the width triage.js layout gives (the panes at
  // SPLIT_CH of the app font's ch beside the tube, folded if it must be;
  // tube.js measured ch), list and thread side by side. relayout calls
  // change as the window crosses it.
  function initSplit() {
    if (!panes || !primary) return;
    function apply() {
      var was = split;
      split = lay.split && !maxed;
      body.classList.toggle('split', split);
      body.classList.toggle('stack', split && lay.stack);
      syncHere();
      if (!split) {
        showSeq++; // an in-flight open must not land on the narrow page
        T.pending = null;
        leaving = false;
        if (B) { raiseNow(); setPrimary(focus); } // the side that had the keys is the one that shows
        syncKeys();
        if (tube) tube.release();
        return;
      }
      if (B) {
        if (!was) { openEvents(); setFocus(primary); }
        besidePanes(!was);
        return;
      }
      if (was) return;
      openEvents();
      setFocus(primary);
      // A thread going wide (or loaded wide) gets its list beside it.
      if (primary === 'thread') {
        var back = backFromReply();
        loadList(threadWant()).then(function () {
          if (back && L.root && L.url === back.list) L.root.scrollTop = back.listTop;
          return framesIn(T.root);
        }).then(tube ? tube.release : null);
      } else if (tube) tube.release();
    }
    function change() {
      if (maxed) {
        maxed = false;
        body.classList.remove('maxed');
        setPrimary(tri.pathKind(location.pathname + location.search) || primary);
      }
      apply();
    }
    applySplit = apply;
    onSplitChange = change;
    apply();
  }

  // Back and forward over the split's own entries swap the pane, not the page.
  window.addEventListener('popstate', function () {
    var kind = tri && tri.pathKind(location.pathname);
    if (!split || !kind) { location.reload(); return; }
    if (kind === 'thread') {
      for (var i = 0; i < L.items.length; i++) {
        if (L.items[i].dataset.url === location.pathname) { select(L, i); break; }
      }
      show(location.pathname, {});
      return;
    }
    if (L.root && location.pathname + location.search === L.url) { clearThread(); return; }
    location.reload();
  });

  if (panes) panes.addEventListener('mousedown', function (e) {
    if (!split) return;
    var m = e.target.closest('main');
    if (m && m === L.root) { if (!B) setFocus('list'); } // beside a reply the list is only clicked
    else if (m && m === T.root) setFocus('thread');
    else if (m && B && m === B.root) setFocus('compose');
  });

  // ---- the thread beside a reply (SPEC.md "Compose page") ------------------
  // /reply is a page of its own, so the draft, Back and the send are
  // compose.js's as on any compose page. Here: the thread it answers,
  // fetched into the thread pane to be read, never written (keys.beside).
  // Split, it stands where it stood when r was pressed. Side by side the
  // draft takes the list's column; stacked the list stays too, and the
  // draft rises from the bottom (raise), the thread scrolling up only if
  // the message answered would be covered. Narrow, the page shows one of
  // the two and Ctrl+. swaps them, the thread loading the first time.
  // The panes of the page left stay drawn until this page's are in place
  // (tube.js hold), both ways, so the two pages read as one.

  // reading: the thread beside the draft has the keys, loaded or not.
  function reading() { return !!B && (split ? focus : primary) === 'thread'; }
  // compose.js: Esc there discards nothing, and a discard goes down first.
  if (B) Pneu.beside = { reading: reading, close: lower };

  // BESIDE_KEY: how the thread stood as r was pressed ({url, msgid, open,
  // at, dy}, and the list beside it: list, listTop), for the reply's page
  // to show it so, and the thread's own once the reply is discarded.
  var BESIDE_KEY = 'pneu:beside';
  var BESIDE_HOLD_MS = 3000;
  var BESIDE_MS = 300; // the draft's way up or down (app.css beside-move)

  function paneTop() { return split && T.root ? T.root.getBoundingClientRect().top : 0; }

  function keepPlace(answered) {
    if (!T.root) return;
    var top = paneTop(), at = null;
    T.items.some(function (a) { at = a; return a.getBoundingClientRect().bottom > top; });
    var place = {
      url: '/t/' + encodeURIComponent(T.root.dataset.account) + '/' + T.root.dataset.thread,
      msgid: answered.dataset.msgid,
      open: T.items.filter(function (a) { return !a.classList.contains('collapsed'); }).map(function (a) { return a.dataset.msgid; }),
      at: at.dataset.msgid, dy: at.getBoundingClientRect().top - top,
      list: split && L.root ? L.url : null, listTop: split && L.root ? L.root.scrollTop : 0,
    };
    storage(function (s) { s.setItem(BESIDE_KEY, JSON.stringify(place)); });
  }

  // keptPlace is that, if it is of the thread at url.
  function keptPlace(url) {
    var v = null;
    try { v = JSON.parse(storage(function (s) { return s.getItem(BESIDE_KEY); })); } catch (e) { /* none */ }
    return v && typeof v.url === 'string' && tri.decodeId(v.url) === tri.decodeId(url) && Array.isArray(v.open) ? v : null;
  }

  // backFromReply puts a thread page come back to from its reply as it
  // stood; a send's redirect is not a way back, and shows what was sent.
  function backFromReply() {
    var nav = window.performance && performance.getEntriesByType ? performance.getEntriesByType('navigation')[0] : null;
    var place = !phone && nav && nav.type === 'back_forward' && T.root ? keptPlace(location.pathname) : null;
    if (!place) return null;
    T.items.forEach(function (a) {
      if (a.classList.contains('collapsed') === place.open.indexOf(a.dataset.msgid) >= 0) toggle(a);
    });
    for (var i = 0; i < T.items.length; i++) if (T.items[i].dataset.msgid === place.msgid) select(T, i, false);
    holdPlace(T.root, place, null);
    return place;
  }

  // framesIn settles once root's open HTML messages are drawn.
  function framesIn(root) {
    var divs = root ? Array.prototype.slice.call(root.querySelectorAll('article.message:not(.collapsed) > .body[data-kind=html]')) : [];
    return Promise.all(divs.map(function (div) {
      return new Promise(function (done) {
        function look() {
          if (!div.isConnected || div.dataset.state === 'empty' || div.dataset.state === 'error') { done(); return true; }
          if (div.dataset.state !== 'done') return false;
          var f = div.__mail && div.__mail.frame, doc = f && f.contentDocument;
          if (!f || (doc && doc.readyState === 'complete' && doc.URL === 'about:srcdoc')) done();
          else f.addEventListener('load', function () { done(); }, { once: true });
          return true;
        }
        if (look()) return;
        var mo = new MutationObserver(function () { if (look()) mo.disconnect(); });
        mo.observe(div, { attributes: true, attributeFilter: ['data-state'] });
      });
    }));
  }

  function answeredIn(items) {
    var f = B.root.querySelector('input[name=in_reply_to]');
    var id = f ? f.value.replace(/^<|>$/g, '') : '';
    return items.filter(function (a) { return tri.decodeId(a.dataset.msgid) === id; })[0] || null;
  }

  // syncAnswered marks the message being answered and names it at the
  // thread's title, where a thread being read says what has scrolled under.
  function syncAnswered(here) {
    var a = answeredIn(T.items);
    T.items.forEach(function (x) { x.classList.toggle('answering', x === a); });
    var name = a && a.querySelector(':scope > header .name'), pos = a && a.querySelector(':scope > header > .pos');
    var text = a ? 'replying to ' + (name && name.textContent || 'this message') + (pos ? ' · ' + pos.textContent : '') : '';
    if (here.textContent !== text) here.textContent = text;
  }

  // besidePanes fills what the layout shows beside the draft. first: the
  // page comes wide, or has just gone so; the draft then rises if the page
  // left is still drawn for it to rise over, and is simply there if not.
  function besidePanes(first) {
    if (!lay.stack) raiseNow();
    var list = null;
    if (lay.stack && !L.root) {
      var place = B.kept || keptPlace(B.url);
      if (place && place.list && tri.listURL(place.list) === place.list && !(history.state && history.state.view)) {
        history.replaceState(Object.assign({}, history.state, { view: place.list }), '');
      }
      var m = /^\/t\/([^/]+)\/([^/]+)$/.exec(B.url);
      list = loadList(m ? { account: tri.decodeId(m[1]), thread: m[2], index: 0 } : null).then(function () {
        if (place && L.root && L.url === place.list) L.root.scrollTop = place.listTop;
      });
    }
    var held = first && tube && tube.held;
    if (held && lay.stack && moving()) {
      B.down = true;
      body.classList.add('beside-down');
    }
    var drawn = Promise.all([list, loadBeside()]).then(function () { return framesIn(T.root); });
    if (!held) return;
    Promise.race([drawn, held]).then(function () {
      if (tube) tube.release();
      return held;
    }).then(raise);
  }

  // raise brings the draft up; the thread follows, as far as it must.
  function raise() {
    if (!B.down) return;
    B.down = false;
    if (T.root && !T.root.scrollTop) { // all of it in sight above the draft: no scrollbar for it
      T.root.classList.add('fits');
      var above = panes.getBoundingClientRect().bottom - B.root.offsetHeight;
      if (T.root.lastElementChild.getBoundingClientRect().bottom + 12 > above) T.root.classList.remove('fits');
    }
    body.classList.add('beside-move');
    void panes.offsetHeight; // the shut row is where the transition starts
    body.classList.remove('beside-down');
    if (T.root && B.answered && B.answered.isConnected) glide(T.root, clearOf(T.root, B.answered, T.root.scrollTop));
    setTimeout(function () { body.classList.remove('beside-move'); }, BESIDE_MS);
  }
  function raiseNow() {
    B.down = false;
    body.classList.remove('beside-down', 'beside-move');
  }

  // lower takes the draft down and the thread back to where it stood, then
  // runs go, which leaves the page.
  function lower(go) {
    if (!split || !lay.stack || !moving() || !T.root) { go(); return; }
    if (B.stop) B.stop();
    var place = B.kept, at = place && T.items.filter(function (a) { return a.dataset.msgid === place.at; })[0];
    body.classList.add('beside-move', 'beside-down');
    if (at) glide(T.root, T.root.scrollTop + at.getBoundingClientRect().top - paneTop() - (Number(place.dy) || 0));
    setTimeout(go, BESIDE_MS);
  }

  // glide scrolls sc to top beside the draft's own motion, in its time.
  function glide(sc, top) {
    var from = sc.scrollTop, t0 = performance.now(), run = B.glide = {};
    function step(now) {
      if (B.glide !== run || !sc.isConnected) return;
      var k = Math.min(1, Math.max(0, (now - t0) / BESIDE_MS));
      sc.scrollTop = from + (top - from) * (1 - Math.pow(1 - k, 3));
      if (k < 1) requestAnimationFrame(step);
      else B.glide = null;
    }
    requestAnimationFrame(step);
  }

  // clearOf is the least scroll from top on that shows all of message a
  // above the draft, or its start when it is too long for that.
  function clearOf(root, a, top) {
    var h1 = root.querySelector(':scope > h1'), r = a.getBoundingClientRect();
    var room = panes.getBoundingClientRect().bottom - B.root.offsetHeight - paneTop();
    var at = r.top - paneTop() + root.scrollTop;
    return Math.max(top, Math.min(at + r.height + 12 - room, at - (h1 ? h1.offsetHeight : 0) - 6));
  }

  function loadBeside() {
    if (T.root || B.loading) return null;
    B.loading = true;
    return fetchMain(B.url, 'thread').then(function (got) {
      B.loading = false;
      var items = Array.prototype.slice.call(got.main.querySelectorAll('article.message'));
      var answered = B.answered = answeredIn(items), place = keptPlace(B.url);
      if (place && !(answered && place.msgid === answered.dataset.msgid)) place = null;
      B.kept = place;
      items.forEach(function (a) {
        if (place) a.classList.toggle('collapsed', place.open.indexOf(a.dataset.msgid) < 0);
        else if (a === answered) a.classList.remove('collapsed');
      });
      panes.appendChild(got.main);
      T.url = B.url;
      T.label = got.label;
      initThread(got.main);
      if (answered) select(T, T.items.indexOf(answered), false);
      holdPlace(got.main, place, answered);
      // No pane was open to hear of a change while this was on its way.
      if (tri.behind(T.label, L.need)) needThread(L.need);
    }).catch(function (err) {
      B.loading = false;
      B.root.removeAttribute('data-beside'); // the draft has the window to itself
      raiseNow();
      if (reading()) toDraft();
      fail('Loading the thread', err);
    });
  }

  // holdPlace scrolls root to where the thread stood, or to the message
  // answered, and keeps it there while the mail frames find their heights:
  // until the reader moves it, and not for long.
  function holdPlace(root, place, answered) {
    var at = place ? T.items.filter(function (a) { return a.dataset.msgid === place.at; })[0] : answered;
    if (!at || !window.ResizeObserver) return;
    var dy = place ? Number(place.dy) || 0 : null;
    function put() {
      if (!at.isConnected) return;
      if (dy === null) { alignMessage(T.items.indexOf(at)); return; }
      var sc = split ? root : document.scrollingElement;
      var top = sc.scrollTop + at.getBoundingClientRect().top - paneTop() - dy;
      if (B && B.glide) return;
      sc.scrollTop = B && split && lay.stack && !B.down && answered && answered.isConnected ? clearOf(root, answered, top) : top;
    }
    var ro = new ResizeObserver(put);
    var timer = setTimeout(stop, BESIDE_HOLD_MS);
    function stop() {
      ro.disconnect();
      clearTimeout(timer);
      ['wheel', 'pointerdown', 'keydown'].forEach(function (n) { root.removeEventListener(n, stop, true); });
      if (B && B.stop === stop) B.stop = null;
    }
    ['wheel', 'pointerdown', 'keydown'].forEach(function (n) { root.addEventListener(n, stop, { capture: true, passive: true }); });
    if (B) B.stop = stop;
    T.items.forEach(function (a) { ro.observe(a); });
    put();
  }

  // swapTo shows kind's side of a narrow reply, each at its own scroll.
  function swapTo(kind) {
    if (split || primary === kind) return;
    B.y[primary] = window.scrollY;
    setPrimary(kind);
    window.scrollTo({ top: B.y[kind] || 0, behavior: 'instant' });
  }

  function toThread() {
    swapTo('thread');
    setFocus('thread');
    loadBeside();
  }

  // toDraft gives the keys back to the field that had them.
  function toDraft() {
    swapTo('compose');
    setFocus('compose');
    var f = B.held && B.held.isConnected && B.held.getClientRects().length ? B.held : B.root.querySelector('textarea');
    if (f) f.focus({ preventScroll: true });
  }

  // besideDrags: a file dragged over a mail frame is the page's, as it is
  // anywhere else on a compose page.
  function besideDrags(doc) {
    ['dragenter', 'dragover', 'drop'].forEach(function (n) {
      doc.addEventListener(n, function (e) {
        var d = Pneu.compose && Pneu.compose.drag;
        if (d) (n === 'drop' ? d.drop : d.over)(e);
      });
    });
  }

  if (B) {
    document.querySelector('#keybar [data-for="compose"] [data-ctx="beside"]').hidden = false;
    // Tab walks from the draft's fields into the thread and back.
    panes.addEventListener('focusin', function (e) {
      if (L.root && L.root.contains(e.target)) return;
      var draft = B.root.contains(e.target);
      if (draft && e.target.matches('input, textarea, select')) B.held = e.target;
      if (split && focus !== (draft ? 'compose' : 'thread')) setFocus(draft ? 'compose' : 'thread');
    });
    // A click or Tab into a mail frame is the frame's: here it is only the
    // window losing the focus to it.
    window.addEventListener('blur', function () {
      var a = document.activeElement;
      if (split && a && a.tagName === 'IFRAME' && T.root && T.root.contains(a)) setFocus('thread');
    });
    if (B.root.contains(document.activeElement) && document.activeElement.matches('input, textarea, select')) B.held = document.activeElement;
  }

  // ---- triage -------------------------------------------------------------
  // POST /tag (internal/web/tag.go is the contract). Requests run one at a
  // time through a queue, so z always sees the id of the action before it
  // and class changes land in keystroke order. Only archive/trash removal is
  // optimistic (so e e e keeps pace); everything else changes the page when
  // the server answers. The undo stack lives in sessionStorage so an action
  // taken on a thread page can be undone from the list it returned to.

  var ready = tri ? Promise.resolve(tri) : new Promise(function (resolve, reject) {
    // base.html doesn't list triage.js yet; fetch it like mailframe.js.
    var s = document.createElement('script');
    s.src = '/static/triage.js';
    s.onload = function () { tri = Pneu.triage; resolve(tri); };
    s.onerror = reject;
    document.head.appendChild(s);
  });
  ready.catch(function () { flash('Could not load triage.js', 'error'); });

  var UNDO_KEY = 'pneu:undo';   // JSON [{id, action, account, thread, prev:{unread, flagged}, at}], oldest first
  var GEN_KEY = 'pneu:gen';     // bumped on every successful write; a restored list reloads when it moved
  var FLASH_KEY = 'pneu:flash'; // {text, at}: a status line that survives leaving a thread

  var LAST_TAG_KEY = 'pneu:lastTag'; // ms; a list opened right after a thread-page action still waits

  var inflight = 0;
  var lastTag = parseInt(storage(function (s) { return s.getItem(LAST_TAG_KEY); }), 10) || 0;
  var queue = Promise.resolve();
  var held = {}; // action id -> {el, index}: rows this page removed, for undo
  // action id -> true: a removal whose ids weren't its row's (listRemove);
  // its row was a guess, so its undo fetches the list instead.
  var guessed = {};

  function enqueue(fn) {
    var p = queue.then(function () { return ready; }).then(fn);
    queue = p.catch(function () {});
    return p;
  }

  function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }

  // tagError is a failed write's error; err.link is a client daemon's
  // Pneu-Link outcome when the server's answer never came (fail says it).
  // err.uncertain: the write failed and may have partly applied (tag.go
  // uncertain): nothing of it is recorded, and its unnamed view is
  // err.epoch/gen. err.spent: an undo found its mail changed since and
  // restored nothing.
  function tagError(res, data) {
    var err = new Error((data && data.error) || 'HTTP ' + res.status);
    err.status = res.status;
    err.undo = data && typeof data.undo === 'string' ? data.undo : '';
    err.link = lk ? lk.outcome(res.headers, data) : '';
    err.uncertain = !!(data && data.error === 'uncertain');
    err.spent = !!(data && data.spent === true);
    err.epoch = data && data.epoch;
    err.gen = data && data.gen;
    return err;
  }

  // tag POSTs one action. A 503 "locked" (a gmi pull holds the Xapian write
  // lock) is retried once after Retry-After; anything else not ok rejects.
  // A write names exactly the messages the page rendered, never a thread,
  // in one request with one undo id; past the server's cap (the phone's
  // or the desk's), or for a row without its whole thread, it sends
  // nothing and says so (opts.refuse, from tri.tagArgs).
  function tag(action, opts) {
    opts = opts || {};
    if (action !== 'undo') {
      var p = opts.refuse ? null : phone ? tri.phoneTag(opts) : tri.deskTag(opts);
      if (!p) return Promise.reject(plainError(opts.refuse || (phone ? tri.TOO_MANY : tri.TOO_MANY_DESK)));
      opts = p;
    }
    return write('/tag', function () { return tri.body(action, opts); });
  }

  function plainError(text) {
    var err = new Error(text);
    err.plain = true;
    return err;
  }

  // write POSTs a form (body(), built once triage.js is in) to one of the
  // write routes, /tag or /attention's, and answers its JSON.
  function write(url, makeBody) {
    inflight++;
    return ready.then(function () {
      var body = makeBody();
      function attempt(retried) {
        return fetch(url, {
          method: 'POST',
          credentials: 'same-origin',
          headers: writeHeaders({ 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }),
          body: body,
        }).then(function (res) {
          return res.json().catch(function () { return null; }).then(function (data) {
            // Only "locked" is sent again: it wrote nothing. An uncertain
            // write never is.
            if (res.status === 503 && data && data.error === 'locked' && !retried) {
              flash('Mail database busy, retrying…');
              return sleep(tri.retryAfter(res.headers.get('Retry-After'))).then(function () { return attempt(true); });
            }
            if (!res.ok || !data || !data.ok) throw tagError(res, data);
            return data;
          });
        });
      }
      return attempt(false);
    }).then(function (data) {
      storage(function (s) { s.setItem(GEN_KEY, String((parseInt(s.getItem(GEN_KEY), 10) || 0) + 1)); });
      if (data.epoch && data.gen) applied(data.epoch, data.gen);
      return data;
    }).finally(function () {
      inflight--;
      lastTag = Date.now();
      storage(function (s) { s.setItem(LAST_TAG_KEY, String(lastTag)); });
      if (!inflight) settleViews();
    });
  }

  // appliedGens: the writes this page made whose answers it applied, by
  // tri.appliedKey; their `view` events are skipped (onView). Bounded:
  // an event comes within moments of its answer.
  var appliedGens = {};
  var appliedOrder = [];
  function applied(epoch, gen) {
    var k = tri.appliedKey(epoch, gen);
    appliedGens[k] = true;
    appliedOrder.push(k);
    if (appliedOrder.length > 200) delete appliedGens[appliedOrder.shift()];
  }

  function gen() { return storage(function (s) { return s.getItem(GEN_KEY); }); }

  function loadStack() { return tri.parse(storage(function (s) { return s.getItem(UNDO_KEY); })); }
  function saveStack(st) { storage(function (s) { s.setItem(UNDO_KEY, JSON.stringify(st)); }); }

  // remember records an action the server can undo (resp.id is absent when
  // nothing was written, e.g. unstar with nothing flagged), and answers its
  // id, or '' when there is nothing to undo.
  // epoch and gen place the entry for undoConflicts.
  function remember(resp, account, thread, prev) {
    if (!resp.id) return '';
    var e = {
      id: resp.id, action: resp.action, account: account, thread: thread, prev: prev, at: Date.now(),
      epoch: resp.epoch, gen: resp.gen,
    };
    saveStack(tri.push(loadStack(), e));
    if (touch) pageUndo(e);
    return resp.id;
  }

  // pageUndos: on the phone, this page's own entries, by id, in case the
  // tab's storage refused them (private mode, a full quota): the toast's
  // Undo on this page still works. An entry leaves when it is undone, by
  // any path. Bounded as the stack is.
  var pageUndos = Object.create(null), pageUndoOrder = [];
  function pageUndo(e) {
    var at = pageUndoOrder.indexOf(e.id);
    if (at >= 0) pageUndoOrder.splice(at, 1);
    pageUndos[e.id] = e;
    pageUndoOrder.push(e.id);
    if (pageUndoOrder.length > tri.UNDO_CAP) delete pageUndos[pageUndoOrder.shift()];
  }

  // ---- status line --------------------------------------------------------

  var statusEl = document.getElementById('status'); // in the key footer (base.html)
  var statusTimer = 0;
  var statusAt = 0;
  var statusKind;
  var statusText = '';
  // statusUndo: the phone's toast's undo, {id, until}, while it shows one.
  var statusUndo = null;
  var statusMore = null; // what flash was given to draw it with (flashLater)
  var toast = Pneu.toast;

  // carryFlash hands a visible status line to the page about to load; the
  // phone's undo goes with it, for the time it has left.
  function carryFlash() {
    if (!statusEl || !statusEl.classList.contains('show') || (statusMore && statusMore.busy !== undefined)) return;
    flashLater(statusText, statusAt, statusKind, statusUndo, statusMore);
  }

  // flash shows text on the status line for its kind's time, or ms. more
  // is how the toast is drawn (toast.js show): short, the words of text it
  // draws; ico; hold, how long until it folds into its Undo, never with
  // none; busy, which stays until something else is said; bare, the ring
  // alone; from. A failure's ico is the alert.
  function flash(text, kind, action, ms, more) {
    // Link hints own the line while up; anything else that writes it ends
    // them first, so Enter is never armed for a destination not shown.
    if (Pneu.actions && Pneu.actions.yieldStatus) Pneu.actions.yieldStatus();
    undoShown = false;
    statusUndo = null;
    statusText = text;
    statusMore = more || null;
    more = more || (kind === 'error' ? { ico: 'alert' } : {});
    if (!statusEl) {
      statusEl = document.createElement('div');
      statusEl.id = 'status';
      statusEl.setAttribute('role', 'status');
      statusEl.setAttribute('aria-live', 'polite');
      document.body.appendChild(statusEl);
    }
    var up = statusEl.classList.contains('show') && !statusEl.classList.contains('hint');
    var total = phone ? PHONE_UNDO_MS : DESK_UNDO_MS;
    ms = ms > 0 ? ms : kind === 'error' ? 6000 : action ? total : more.ico === 'tick' ? 2500 : 4000;
    var btn = null;
    if (action && action.label) {
      btn = { label: action.label, key: action.key, run: function () { statusEl.className = ''; action.run(); } };
      if (action.undo) {
        statusUndo = action.undo;
        btn.until = action.undo.until;
        btn.total = total;
        btn.hold = kind ? 0 : more.hold;
      }
    }
    toast.show(statusEl, { text: text, short: more.short, ico: more.ico, undo: btn, busy: more.busy, bare: more.bare, from: more.from }, up);
    statusEl.className = 'show' + (kind ? ' ' + kind : '');
    statusAt = Date.now();
    statusKind = kind;
    clearTimeout(statusTimer);
    if (more.busy === undefined) statusTimer = setTimeout(hideFlash, ms);
  }

  function hideFlash() {
    clearTimeout(statusTimer);
    if (statusEl) statusEl.className = '';
    statusUndo = null;
  }

  Pneu.flash = flash; // compose.js: "Draft restored", Sending…
  Pneu.hideFlash = hideFlash; // compose.js: a send that is out no more

  // statusNode shows node on the status line until statusNode(null): link
  // hints (actions.js) put their prompt and the selected destination here,
  // in full, so the line grows upward while one is up (app.css #status.hint).
  function statusNode(node) {
    if (!statusEl) flash('');
    clearTimeout(statusTimer);
    if (!node) {
      if (statusEl.classList.contains('hint')) { statusEl.className = ''; statusEl.replaceChildren(); }
      return;
    }
    toast.clear();
    statusEl.removeAttribute('data-folded');
    statusEl.replaceChildren(node);
    statusEl.className = 'show hint';
    statusKind = '';
  }

  var undoShown = false; // the line shows an undo toast (done)

  // undoAction is a toast's Undo. The desk's is z's, the newest entry, and
  // names the key; its until is the toast's end alone, since z has none.
  // The phone's undoes the entry id names and nothing else, until its
  // time is up (until, ms since the epoch: it may be carried to another
  // page): a later action, finished first, is never what it takes back.
  function undoAction(id, until) {
    until = until || Date.now() + (phone ? PHONE_UNDO_MS : DESK_UNDO_MS);
    if (!touch) return { label: 'Undo', key: 'z', undo: { id: id, until: until }, run: undo };
    return {
      label: 'Undo',
      undo: { id: id, until: until },
      run: whenReady(function () {
        if (Date.now() >= until) { flash('Too late to undo'); return; }
        undo(id);
      }),
    };
  }

  // doneMore is how the toast after action is drawn: the action's word and
  // icon, folding once read.
  function doneMore(action) { return { short: tri.label(action), ico: toast.iconOf(action), hold: toast.HOLD_MS }; }

  // done says action was done. The phone's toast says to a screen reader
  // what it was done to (subject), and a tap anywhere on it undoes.
  // undoable is remember's answer: the entry's id, or ''.
  function done(action, undoable, subject) {
    var text = touch ? touch.doneText(tri.label(action), subject) : tri.label(action);
    flash(text, '', undoable ? undoAction(undoable) : null, 0, doneMore(action));
    undoShown = undoable;
    stripSync();
  }

  // undoConflict: another window wrote the thread z would undo. z still
  // undoes this window's action (last writer wins); the toast says so.
  // The phone's names the entry its toast showed.
  function undoConflict(id, until) {
    if (!touch) {
      flash('Changed elsewhere · z undoes yours anyway', '', { label: 'Undo', run: undo });
      undoShown = true;
      return;
    }
    // The phone's keeps its own deadline: what is left of it, or gone.
    var left = until - Date.now();
    if (!(left > 0)) { hideFlash(); return; }
    flash('Changed elsewhere · Undo takes yours back anyway', '', undoAction(id, until), left);
    undoShown = id;
  }

  // fail says a write failed. On a client, one that never reached the
  // server says so (safe to press again), and one whose outcome is unknown
  // says the next hello will show the truth (onHello reconciles by gen).
  function fail(what, err) {
    if (err && err.plain) { flash(err.message, 'error'); return; }
    var lt = err && err.link && lk && lk.failText(err.link, linkInfo);
    if (lt) { flash(lt, 'error'); return; }
    flash(what + ' failed: ' + (err && err.message || 'network error'), 'error');
  }

  // failed says a write failed. One that may have partly applied
  // (err.uncertain) has nothing to undo and is never retried: the panes
  // are fetched again, since the page can't tell what shows.
  function failed(what, err) {
    if (!err || !err.uncertain) { fail(what, err); return; }
    refetchAt(err);
    flash(tri.uncertainLine(what), 'error');
  }

  // refetchAll fetches the list and the open thread again, whatever they
  // show: nothing was written to label them by.
  function refetchAll() {
    if (L.root) reloadWhenQuiet();
    if (T.root) threadChanged();
  }

  // refetchAt fetches the list, and the open thread, again unless they
  // already show the write labeled err.epoch/gen.
  function refetchAt(err) {
    var at = tri.viewLabel(err.epoch, err.gen);
    if (!at) return;
    needList(at);
    if (openRef()) needThread(at);
  }

  // starredChanged: a star changed on Starred, whose rows are what is
  // starred: the list is fetched again.
  function starredChanged() {
    if (L.root && L.root.dataset.view === 'starred') reloadWhenQuiet();
  }

  // flashLater hands text to the next page's status line; undo ({id,
  // until}) puts that Undo on it there, for the time it has left, and more
  // (flash) is how it is drawn: folded by then, if it would be.
  // It answers whether the tab kept it.
  function flashLater(text, at, kind, undo, more) {
    var v = { text: text, at: at || Date.now(), kind: kind };
    if (undo) v.undo = { id: undo.id, until: undo.until };
    if (more) { v.short = more.short; v.ico = more.ico; v.hold = more.hold; v.from = more.from; }
    var json = JSON.stringify(v);
    return storage(function (s) { s.setItem(FLASH_KEY, json); return s.getItem(FLASH_KEY) === json; }) === true;
  }

  function flashStored() {
    var v = storage(function (s) { var x = s.getItem(FLASH_KEY); s.removeItem(FLASH_KEY); return x; });
    try { v = JSON.parse(v); } catch (e) { return; }
    if (!v || typeof v.text !== 'string') return;
    var more = { short: typeof v.short === 'string' ? v.short : '', ico: typeof v.ico === 'string' ? v.ico : '', hold: v.hold > 0 ? v.hold : 0, from: typeof v.from === 'string' ? v.from : '' };
    var u = v.undo, left = 0;
    if (u && typeof u.id === 'string' && /^[0-9a-f]{1,64}$/.test(u.id) && typeof u.until === 'number') left = u.until - Date.now();
    if (left > 0) {
      flash(v.text, v.kind, undoAction(u.id, u.until), left, more);
      undoShown = u.id;
      return;
    }
    if (u || !(Date.now() - v.at < 4000)) return; // an undo whose time is up says nothing
    flash(v.text, v.kind, null, 0, more);
  }

  // ---- list triage --------------------------------------------------------

  function classes(el) {
    return { unread: el.classList.contains('unread'), flagged: el.classList.contains('flagged') };
  }

  // listCount keeps the pager row with the rows: a removal or an undo may
  // change the page's first or last row (updatePager); and the phone's
  // the sweep, which has nothing to take once they are gone.
  function listCount() { updatePager(); sweepButton(); }

  function clearSelection() {
    if (L.items[L.sel]) L.items[L.sel].classList.remove('selected');
    L.sel = -1;
  }

  // takeRow pulls row i out of the list (animated) and selects its successor.
  // In the split, a row that was the open thread hands the pane to the new
  // cursor row, or empties it with the list. With motion (motion.js leave)
  // the row slides out and its gap closes, the next row moving up into the
  // cursor, which stays put (or follows up from the last row); the
  // selection changes now and the next key acts on it while that runs.
  // An emptied list draws its mark.
  function takeRow(i) {
    var el = L.items[i];
    var wasShown = split && shown(el);
    var anim = moving();
    if (L.cursor) L.cursor.settle();
    clearSelection();
    L.items.splice(i, 1);
    var n = tri.nextIndex(i, L.items.length);
    // A section's header between them: the next row doesn't move into the slot.
    var stay = n === i && !(el.nextElementSibling && el.nextElementSibling.classList.contains('sec'));
    if (anim) {
      if (n === i) rowInView(el); // the slot the next row moves into
      if (n >= 0) select(L, n, n !== i, 'keep');
      mo.leave(el, L.cursor, n >= 0 ? { row: L.items[n], stay: stay } : null);
      if (n < 0) mo.draw(L.root.querySelector('.empty-mark'));
    } else {
      el.classList.add('removing');
      setTimeout(function () { if (el.classList.contains('removing')) el.remove(); }, 150);
      if (n >= 0) select(L, n);
      else if (L.cursor) L.cursor.to(null);
    }
    listCount();
    if (wasShown) {
      leaving = true; // the pane's thread is gone: its keys wait for the next one
      if (n >= 0) advance();
      else clearThread();
    }
    return { el: el, index: i, shown: wasShown, url: L.url, render: L.render };
  }

  // putRow re-inserts a row taken by takeRow at its old position and selects
  // it; if it was the open thread, it opens again.
  function putRow(h) {
    if (L.cursor) L.cursor.settle(); // a leave still running ends first
    var i = Math.min(h.index, L.items.length);
    h.el.classList.remove('removing', 'leaving');
    if (swipes) swipes.restore(h.el);
    var before = L.items[i] || null;
    var ol = L.root.querySelector('ol');
    if (sectioned()) before = tri.homeBefore(before, h.el.dataset.attn);
    if (before) before.parentNode.insertBefore(h.el, before);
    else ol.appendChild(h.el);
    clearSelection();
    L.items.splice(i, 0, h.el);
    // A refresh may have rendered the list without this row; it's back, not
    // new mail, so the next refresh mustn't open it in.
    var key = rowId(h.el.dataset.account, h.el.dataset.thread);
    if (L.shown && L.shown.keys.indexOf(key) < 0) L.shown.keys.push(key);
    if (mo) mo.undraw(L.root.querySelector('.empty-mark'));
    if (moving()) {
      select(L, i, undefined, L.cursor ? 'keep' : undefined);
      mo.enter(h.el, L.cursor);
    } else {
      select(L, i);
    }
    listCount();
    if (h.shown && split) show(h.el.dataset.url, { history: 'replace' });
  }

  // rowArgs: what action on a list row names (tri.writeArgs). Star and
  // unread act on the row's matched messages (data-msgids; on Starred only
  // the flagged ones); archive, trash, spam and unstar on the whole thread
  // as rendered (data-thread-ids), as on the thread page.
  function rowArgs(action, row) {
    return tri.tagArgs(action, row.dataset, 'row', phone);
  }

  // listRemove archives, trashes or spams the cursor row's thread: the ids
  // are taken at the keypress, the row's, or args when the thread pane
  // beside it is what the key was typed in (threadRemove): the messages
  // that pane shows, which may not be the row's.
  function listRemove(action, args) {
    var row = cur(L);
    if (!row || sweepHolds()) return;
    var why = tri.skip(action, L.root.dataset.view, phone);
    if (why) { flash(why); return; }
    // The pane's messages may not be the row's (a reply the row's render
    // didn't have, or the other way round): the row's leaving is then a
    // guess, and the list is fetched again once the write is in.
    var other = !!args && !tri.sameIds(args.ids, row.dataset.threadIds);
    args = args || rowArgs(action, row);
    if (args.refuse) { flash(args.refuse, 'error'); return; }
    var prev = classes(row);
    var h = tri.removes(action, L.root.dataset.view) ? takeRow(L.sel) : null;
    enqueue(function () { return tag(action, args); }).then(function (resp) {
      var undoable = remember(resp, row.dataset.account, row.dataset.thread, prev);
      if (h && undoable && !other) held[resp.id] = h;
      if (undoable && other) guessed[resp.id] = true;
      done(action, undoable, subjectOf(row));
      if (other) reloadWhenQuiet();
      if (h) sectionsMoved();
    }, function (err) {
      if (h) unTake(h);
      failed(tri.verb(action), err);
    });
  }

  // unTake puts back a row a write took and then failed, as an undo would
  // (tri.putBack): only into the list and render it left, and never beside
  // its own thread's row. A list paged or fetched since is fetched again
  // instead, so a row never lands on a page that didn't draw it.
  function unTake(h) {
    if (!L.root) return;
    if (tri.putBack(h, { url: L.url, render: L.render, sectioned: sectioned(), listed: !!rowFor({ account: h.el.dataset.account, thread: h.el.dataset.thread }) })) {
      putRow(h);
      sectionsMoved();
      return;
    }
    listMoved();
  }

  // sectioned: the list is Inbox in sections, with Later and Noise folded
  // under it (list.html data-sections; docs/inbox.md, 2).
  function sectioned() { return !!(L.root && L.root.hasAttribute('data-sections')); }

  // sectionsMoved takes a sectioned Inbox from the server again after a
  // change on it, done or put back: patched in place it could keep a
  // header over nothing, a row under the wrong one, or a stale fold. The
  // plain list's patch stands. It is one in-place fetch in every layout,
  // never a reload, so the URL, the toast and its Undo, and an open or
  // maximized pane stay: asked here, and wanted until a list fetched after
  // the ask lands (loadList), however the layout, a finger or the phone's
  // stream held it off meanwhile. The cursor stays on its row, by account
  // and thread, else in its slot (cursorWant).
  var sectionsAsked = 0, sectionsDone = 0;
  function sectionsWanted() { return sectionsDone < sectionsAsked; }
  function sectionsMoved() { if (sectioned()) listMoved(); }

  // listMoved asks for the same in-place fetch on any list: a failed
  // removal not put back, a correction on Later or Noise (their why-line
  // is the server's), and the sweep and its undo however they ended.
  // own (a sweep or its undo) makes the in-place fetch win on any layout
  // (inPlace).
  function listMoved(own) {
    if (!L.root) return;
    if (own) inPlace = true;
    sectionsAsked++;
    refreshList();
  }

  // inPlace: a sweep or its undo is running or has asked for the list. A
  // reload a view event arms meanwhile (reloadWhenQuiet) is taken by the
  // in-place fetch instead, which would otherwise step aside for it and
  // lose the toast's Undo; it holds until a list at least as new as the
  // one that reload wanted has landed (loadList).
  var inPlace = false;

  // whyShown: the list is Later or Noise, whose rows say why they are
  // there in the server's words (docs/inbox.md, 5), the lists the sweep
  // empties.
  function whyShown() { return !!(L.root && tri.sweeps(L.root.dataset.view)); }

  // stirring counts, by thread, the star, read and undo writes asked for
  // and not yet answered. A row's star is drawn only when its write
  // answers, so until then the row may not be as the server has it, and a
  // swipe on it is Archive, which loses nothing (startSwipe). stir(account,
  // thread) counts one and returns what ends it.
  var stirring = Object.create(null);
  function stir(account, thread) {
    var k = rowId(account, thread), over = false;
    stirring[k] = (stirring[k] || 0) + 1;
    return function () {
      if (over) return;
      over = true;
      if (--stirring[k] <= 0) delete stirring[k];
    };
  }

  // listToggle runs star/unstar or unread on the selected row. The action is
  // chosen when the request runs, so s s pressed fast stars then unstars.
  // A refetch replaces the list's rows, never patches them, so row's ids
  // are still the ones it was rendered with.
  function listToggle(pick, unread, data) {
    var row = cur(L);
    if (!row || sweepHolds()) return;
    if (unread) noRead[rowId(row.dataset.account, row.dataset.thread)] = true;
    var action, settle = stir(row.dataset.account, row.dataset.thread);
    enqueue(function () {
      action = pick(row);
      var prev = classes(row);
      return tag(action, data ? tri.tagArgs(action, data, 'row', phone) : rowArgs(action, row)).then(function (resp) {
        if (action === 'star') setFlag(row, true);
        if (action === 'unstar') setFlag(row, false);
        if (action === 'unread') row.classList.add('unread');
        if (action === 'read') row.classList.remove('unread'); // the phone's sheet
        if (inPane(row)) applyResp(resp, T.items);
        wroteOpen(row.dataset.account, row.dataset.thread, resp);
        done(action, remember(resp, row.dataset.account, row.dataset.thread, prev), subjectOf(row));
        if (action === 'unstar') starredChanged();
      }, function (err) {
        failed(tri.verb(action), err);
      });
    }).catch(function (err) { fail(tri.verb(action || 'star'), err); }).then(settle, settle);
  }

  // setFlag stars or unstars a row; a change pops the star (motion.js; the
  // phone's is the set's icon, there or not, as in the local inbox), and on
  // Later moves the row's part in the sweep (a starred one is kept).
  function setFlag(row, on) {
    if (row.classList.contains('flagged') === on) return;
    row.classList.toggle('flagged', on);
    if (touch) touch.setIcon(row.querySelector('.subject'), on ? 'starred' : '');
    else if (mo) mo.star(row, on);
    sweepButton();
  }

  function rowFor(e) {
    for (var i = 0; i < L.items.length; i++) {
      if (L.items[i].dataset.thread === e.thread && L.items[i].dataset.account === e.account) return L.items[i];
    }
    return null;
  }

  // undoOnList puts the list back after an undo. A sectioned Inbox is
  // fetched again by undo whatever happens here (sectionsMoved).
  function undoOnList(e) {
    if (guessed[e.id]) { delete guessed[e.id]; if (!sectioned()) reloadWhenQuiet(); return; }
    var h = held[e.id];
    if (h) {
      delete held[e.id];
      if (tri.putBack(h, { url: L.url, render: L.render, sectioned: sectioned(), listed: !!rowFor(e) })) { putRow(h); return; }
    }
    var row = rowFor(e);
    if (row && e.prev) {
      row.classList.toggle('unread', !!e.prev.unread);
      setFlag(row, !!e.prev.flagged);
      return;
    }
    // Taken on a thread page, or before a reload: the row isn't here to put back.
    if (!row && tri.removes(e.action, L.root.dataset.view) && !sectioned()) {
      if (split) { refreshList(); return; }
      if (primary !== 'list') return;
      if (touch) { phoneReload('Undid ' + e.action); return; }
      flashLater('Undid ' + e.action);
      location.reload();
    }
  }

  // ---- The sweep (docs/inbox.md, 5) ---------------------------------------
  // A on Later and Noise, and the phone's button there: every thread the
  // page drew, with one undo. Noise's goes to Trash; Later's sends each
  // row its usual way (tri.sweepAction: the server's data-usual, Archive
  // for a starred one). It is one ordinary trash or archive per account
  // and action (tri.sweepPlan), one after the other, each with its rows'
  // ids, so each has every rule a single write has; never a thread, never
  // another page's rows, never a new route. A write's rows leave once it
  // is in, and its part of the undo is stored at once (rememberSweep). A
  // write that failed, or whose outcome is unknown, is named as such;
  // nothing is sent again by itself. However it ends, the list is taken
  // from the server again in place. While it runs a second press does
  // nothing, and every other write and undo is turned away (sweepHolds),
  // so nothing acts on a row it is taking.
  var sweeping = false;
  var sweepBusy = '';
  var sweepDone = 0, sweepOf = 0, sweepIco = ''; // the writes answered, of how many
  // sweepShow says a sweep is running, until something else is said: the
  // ring fills a write at a time, or turns when there is only one.
  function sweepShow() {
    flash(sweepBusy, '', null, 0, { ico: sweepIco, busy: sweepOf > 1 ? sweepDone / sweepOf : -1 });
  }
  function sweepStep() {
    sweepDone++;
    if (sweepOf > 1 && statusText === sweepBusy) toast.fill(sweepDone / sweepOf);
  }
  function sweepHolds() {
    if (sweeping) sweepShow();
    return sweeping;
  }

  // failWhy is a refused write's reason in a few words, for a line that
  // names more than one.
  function failWhy(err) {
    var lt = err && err.link && lk && lk.failText(err.link, linkInfo);
    return lt || (err && err.message) || 'error';
  }

  // sweepRows is the page's rows as the sweep takes them: account, the
  // thread's ids, and what this row gets.
  function sweepRows(rows) {
    var view = L.root.dataset.view;
    return rows.map(function (r) {
      return { account: r.dataset.account, threadIds: r.dataset.threadIds, action: tri.sweepAction(view, r.dataset.usual, r.classList.contains('flagged')) };
    });
  }

  // sweepButton draws the phone's button as the sweep and the rows stand:
  // what it would do now (Trash all, Archive all, or Clear and the
  // split), off while one runs, and once the rows are gone (a second tap
  // would take the toast's Undo away to say there is nothing).
  function sweepButton() {
    var b = L.root && L.root.querySelector(':scope > .sweep .sweep-all');
    if (!b) return;
    var d = tri.sweepButton(sweepRows(L.items));
    var nm = b.querySelector('.nm'), sp = b.parentNode.querySelector('.split');
    if (nm) nm.textContent = d.label;
    if (sp) { sp.textContent = d.split; sp.hidden = !d.split; }
    touch.setIcon(b, touch.ICONS[d.icon]);
    b.disabled = sweeping || !L.items.length;
  }

  // sweepSaid puts a sweep's or its undo's outcome on the status line,
  // with the Undo of the group id when there is one. It folds later than
  // one action's, for its counts, and one that went wrong never does
  // (flash).
  function sweepSaid(text, kind, id) {
    var ms = id ? (phone ? PHONE_UNDO_MS : DESK_UNDO_MS) : kind === 'error' ? 6000 : 4000;
    flash(text, kind, id ? undoAction(id) : null, ms, { ico: kind ? 'alert' : sweepIco, hold: toast.READ_MS });
    undoShown = id;
  }

  // sweepAll is A, and the phone's button; a key held down repeats
  // nothing.
  function sweepAll(e) {
    if (e && e.repeat || sweeping || !L.root) return;
    if (!tri.sweeps(L.root.dataset.view)) { flash('A sweeps Later and Noise alone'); return; }
    var rows = L.items.slice();
    if (!rows.length) return;
    var plan = tri.sweepPlan(sweepRows(rows), phone);
    if (plan.refuse) { flash(plan.refuse, 'error'); return; }
    sweeping = true;
    sweepBusy = plan.words.busy;
    sweepDone = 0;
    sweepOf = plan.groups.length;
    sweepIco = tri.sweepButton(sweepRows(rows)).icon;
    inPlace = true;
    sweepButton();
    sweepShow();
    var out = [], sent = [], group = null;
    function finish() {
      sweeping = false;
      sweepButton();
      // The chain broke: a write sent and not settled may have been
      // done; one never sent wasn't.
      var results = plan.groups.map(function (g, i) {
        return out[i] || (sent[i] ? { account: g.account, action: g.action, outcome: 'unknown' } : { account: g.account, action: g.action, outcome: 'failed', why: 'not sent' });
      });
      var bad = results.some(function (r) { return r.outcome === 'failed' || r.outcome === 'unknown'; });
      sweepSaid(tri.sweepLine(results), bad ? 'error' : '', group ? group.id : '');
      listMoved(true);
    }
    enqueue(function () {
      return plan.groups.reduce(function (chain, g, i) {
        return chain.then(function () {
          sent[i] = true;
          return tag(g.action, { account: g.account, ids: g.ids }).then(function (resp) {
            if (resp.id) group = rememberSweep(group, { id: resp.id, account: g.account, action: g.action }, resp);
            out[i] = { account: g.account, action: g.action, outcome: resp.id ? 'done' : 'unchanged', threads: g.threads };
            dropRows(g.rows.map(function (k) { return rows[k]; }));
          }, function (err) {
            var o = tri.writeOutcome(err);
            out[i] = { account: g.account, action: g.action, outcome: o, why: o === 'failed' ? failWhy(err) : '' };
            if (err && err.uncertain) refetchAt(err);
          }).then(sweepStep);
        });
      }, Promise.resolve());
    }).then(finish, finish);
  }

  // rememberSweep stores a sweep's part on the undo stack the moment its
  // write is in, so the stack never lags a write the server took: the
  // sweep is one entry, under its first part's id, its parts oldest first,
  // each one account's trash or archive. It answers the entry.
  function rememberSweep(e, part, resp) {
    var parts = (e ? e.sweep : []).concat([part]);
    var next = {
      id: e ? e.id : part.id, action: parts.every(function (p) { return p.action === 'trash'; }) ? 'trash' : 'archive',
      at: e ? e.at : Date.now(), epoch: resp.epoch, gen: resp.gen, sweep: parts,
    };
    saveStack(tri.push(tri.take(loadStack(), next.id).stack, next));
    if (touch) pageUndo(next);
    return next;
  }

  // dropRows takes rows an archive took out of the list at once: the
  // cursor goes to the row now in the first one's slot, and a pane beside
  // the list that showed one of them is emptied.
  function dropRows(rows) {
    var at = rows.map(function (r) { return L.items.indexOf(r); }).filter(function (i) { return i >= 0; });
    if (!at.length) return;
    var first = Math.min.apply(null, at);
    var wasShown = split && rows.some(function (r) { return L.items.indexOf(r) >= 0 && shown(r); });
    if (L.cursor) L.cursor.settle();
    clearSelection();
    rows.forEach(function (r) {
      var i = L.items.indexOf(r);
      if (i < 0) return;
      L.items.splice(i, 1);
      r.remove();
    });
    var n = tri.nextIndex(first, L.items.length);
    if (n >= 0) select(L, n);
    else if (L.cursor) L.cursor.to(null);
    if (n < 0 && moving()) mo.draw(L.root.querySelector('.empty-mark'));
    listCount();
    if (wasShown) clearThread();
  }

  // ---- thread triage ------------------------------------------------------

  // Thread actions capture the pane's element and articles when the key is
  // pressed: in the split the pane can hold another thread by the time the
  // queue gets to them.
  var leaving = false;

  // threadArgs: what action on the open thread names (tri.tagArgs).
  function threadArgs(action, root) {
    return tri.tagArgs(action, root.dataset, 'thread', phone);
  }

  function threadState(arts) {
    return {
      unread: arts.some(function (a) { return a.classList.contains('unread'); }),
      flagged: arts.some(function (a) { return a.classList.contains('flagged'); }),
    };
  }

  // syncRow mirrors a thread's read/star state onto its list row, if listed.
  // With ids (what the pane wrote for), a row that lists other messages is
  // not painted from the pane, whose state isn't the row's: the list is
  // fetched again.
  function syncRow(root, arts, ids) {
    var row = root && rowFor({ thread: root.dataset.thread, account: root.dataset.account });
    if (!row) return;
    if (ids !== undefined && !tri.sameIds(ids, row.dataset.threadIds)) { reloadWhenQuiet(); return; }
    var st = threadState(arts);
    row.classList.toggle('unread', st.unread);
    setFlag(row, st.flagged);
  }

  // applyResp mirrors what a response wrote onto the articles it names:
  // each group's changes on its ids.
  function applyResp(resp, arts) {
    var gs = Array.isArray(resp.groups) ? resp.groups : [{ ids: resp.ids, changes: resp.changes }];
    gs.forEach(function (g) { if (g) applyChanges(g.ids, g.changes, arts); });
  }

  // wroteOpen: a write this page made on account's thread succeeded with
  // resp. If that is the open thread, a refetch rendered before it is
  // refused (refetchThread).
  function wroteOpen(account, thread, resp) {
    var at = resp && tri.viewLabel(resp.epoch, resp.gen);
    if (!at || !T.root || T.root.dataset.account !== account || T.root.dataset.thread !== thread) return;
    if (!T.wrote || tri.behind(T.wrote, at)) T.wrote = at;
  }

  // applyChanges mirrors a response's tag changes onto the articles it named.
  function applyChanges(ids, changes, arts) {
    var set = Object.create(null); // keyed by Message-ID: no inherited names
    (ids || []).forEach(function (id) { set[tri.decodeId(id)] = true; });
    arts.forEach(function (a) {
      if (!set[tri.decodeId(a.dataset.msgid)]) return;
      (changes || []).forEach(function (c) {
        var name = c.slice(1);
        if (name === 'unread' || name === 'flagged') a.classList.toggle(name, c[0] === '+');
      });
    });
  }

  // leave goes back to the list the thread was opened from.
  // history.back() only when the list opened this thread (then it's the
  // previous entry); a restored list reloads itself if stale (pageshow).
  function leave() {
    if (touch) {
      slow = null;
      if (openedFrom() && history.length > 1) history.back();
      else location.href = storedView();
      return;
    }
    var f = from();
    if (f && f.here && history.length > 1) history.back();
    else location.href = storedView();
  }

  // ---- the phone's advance (docs/phone-native.md "Archive opens the next
  // thread") ------------------------------------------------------------
  // advancing: a thread's Archive, Trash or Spam has been said on this
  // page, toast and Undo, and the page is asking for the next thread to
  // open in its place. While it is, the strip's writes are refused
  // (paneBusy) and nothing reloads the page (reloadSoon). NEXT_MS is the
  // whole ask's time, every HEAD's together; GONE_MS how long a page that
  // asked to be replaced may still be here before the replace is taken
  // not to have happened.
  // slow is the handoff of a replace so taken back: the page was only slow
  // if it hides after all, and leaves it again then (leftSlow), unless it
  // has left for somewhere else since.
  var advancing = false;
  var slow = null;
  function leftSlow() {
    if (!slow) return;
    var json = JSON.stringify(Object.assign(slow, { at: Date.now() }));
    slow = null;
    storage(function (s) { s.setItem(FROM_KEY, json); });
  }
  var NEXT_MS = 2000;
  var GONE_MS = 1000;

  // phoneLeft is the phone's way on once root's thread has left its list
  // by action, undoable its undo entry's id or ''. Without the list this
  // entry was opened from and a thread under it there, back to the list
  // (toList). With them, the toast is said here at once and the threads
  // are asked for in turn: the first that answers 200 opens in this
  // page's place (go), and with none, back to the list.
  function phoneLeft(action, root, undoable) {
    var subject = subjectOf(root.querySelector(':scope > h1'));
    var text = touch.doneText(tri.label(action), subject), more = doneMore(action);
    var list = openedFrom();
    var st = history.state;
    var next = tri.nextPaths(st && st.next);
    var tries = tri.nextCandidates(next);
    if (!list || !tries.length || !undoable) {
      toList(text, undoable, undoable ? undoAction(undoable).undo : null, more, function () {
        if (T.root === root) leaving = false;
        done(action, undoable, subject);
      });
      return;
    }
    done(action, undoable, subject);
    var undo = statusUndo; // {id, until}: what the next page's toast has left
    var account = root.dataset.account, thread = root.dataset.thread;
    var deadline = Date.now() + NEXT_MS;
    advancing = true;
    // shows: the page still shows the thread written, narrow (a refetch
    // draws it in a new element).
    function shows() {
      return !!T.root && T.root.dataset.account === account && T.root.dataset.thread === thread && !split;
    }
    // undone: the write's entry was taken back since (undo drops it from
    // the page's own entries first, whatever the tab kept).
    function undone() { return !pageUndos[undoable]; }
    // settle ends the advance where the page is: the thread stays, its
    // toast as it is.
    function settle() {
      advancing = false;
      if (T.root === root || shows()) leaving = false;
      touchReleased();
    }
    // back ends it at the list, but an advance takes a held page nowhere:
    // not to the next thread (advanceStep), and no more to the list.
    function back() {
      if (touchHolds()) { settle(); return; }
      advancing = false;
      toList(text, undoable, undo, more, settle);
    }
    function ask(i) {
      if (undone() || !shows()) { settle(); return; }
      var left = deadline - Date.now();
      if (i >= tries.length || !(left > 0)) { back(); return; }
      headOK(tries[i], left).then(function (ok) {
        if (ok && Date.now() < deadline) go(tries[i]);
        else ask(i + 1);
      });
    }
    // go runs as the 200 arrives, all of it at once.
    function go(path) {
      var step = tri.advanceStep({ undone: undone(), moved: !shows(), held: touchHolds(), hidden: document.visibilityState === 'hidden' });
      if (step === 'list') { back(); return; }
      if (step !== 'go') { settle(); return; }
      var h = tri.handoff(list, next, path, Date.now());
      var json = h && JSON.stringify(h);
      var to = tri.threadPath(path);
      if (!keptUndo(undoable) || !flashLater(text, 0, '', undo, more) || !json || !to ||
          storage(function (s) { s.setItem(FROM_KEY, json); return s.getItem(FROM_KEY) === json; }) !== true) {
        forget();
        settle();
        return;
      }
      try {
        location.replace(to);
      } catch (e) {
        forget();
        settle();
        return;
      }
      slow = null;
      setTimeout(function () {
        storage(function (s) { if (s.getItem(FROM_KEY) === json) s.removeItem(FROM_KEY); });
        slow = h;
        settle();
      }, GONE_MS);
    }
    function forget() {
      storage(function (s) { s.removeItem(FLASH_KEY); s.removeItem(FROM_KEY); });
    }
    ask(0);
  }

  // toList is the phone's way back to the list after a removal: the toast
  // handed to it, its Undo only with the undo entry the tab kept as well
  // (read back); when the tab won't keep the one or the other, stay()
  // keeps the thread open with its Undo here, and Back is the way on.
  function toList(text, undoable, undo, more, stay) {
    if (undoable && !keptUndo(undoable)) { stay(); return; }
    if (!flashLater(text, 0, '', undoable ? undo : null, more)) { stay(); return; }
    leave();
  }

  // keptUndo: the tab's undo stack has id's entry, as read back.
  function keptUndo(id) {
    return !!id && loadStack().some(function (e) { return e && e.id === id; });
  }

  // headOK asks whether path, a thread path, is there: a same-origin HEAD
  // answering 200 within ms. A thread page's GET or HEAD marks nothing
  // read (that is readOnOpen's write); a redirect, an error or no answer
  // in time is no.
  function headOK(path, ms) {
    var ctl = typeof AbortController === 'function' ? new AbortController() : null;
    var timer = 0;
    var late = new Promise(function (resolve) {
      timer = setTimeout(function () { if (ctl) ctl.abort(); resolve(false); }, ms);
    });
    var asked = fetch(path, { method: 'HEAD', credentials: 'same-origin', cache: 'no-store', redirect: 'manual', signal: ctl ? ctl.signal : undefined })
      .then(function (res) { return res.status === 200; }, function () { return false; });
    return Promise.race([asked, late]).then(function (ok) { clearTimeout(timer); return ok; });
  }

  // threadRemove archives, trashes or spams the open thread. In the split it is the
  // list's action on the thread's row, so the row leaves the list and the
  // pane moves to the next one; a thread the list doesn't show just closes.
  function threadRemove(action) {
    if (!T.root || paneBusy() || sweepHolds()) return;
    var root = T.root;
    var why = tri.skip(action, root.dataset.in, phone);
    if (why) { flash(why); return; }
    // The key was typed in the thread: it acts on the messages the pane
    // shows, taken now, whichever path takes the row.
    var args = threadArgs(action, root);
    if (args.refuse) { flash(args.refuse, 'error'); return; }
    if (split && L.root) {
      var row = rowFor({ thread: root.dataset.thread, account: root.dataset.account });
      if (row) { select(L, L.items.indexOf(row)); listRemove(action, args); return; }
    }
    leaving = true;
    var prev = threadState(T.items);
    var inSplit = split && !!L.root;
    enqueue(function () { return tag(action, args); }).then(function (resp) {
      var undoable = remember(resp, root.dataset.account, root.dataset.thread, prev);
      if (inSplit) {
        if (T.root === root) clearThread();
        done(action, undoable);
        sectionsMoved(); // a Later or Noise thread beside Inbox: its section moved
        return;
      }
      if (touch) { phoneLeft(action, root, undoable); return; }
      flashLater(tri.label(action), 0, '', undoable ? undoAction(undoable).undo : null, doneMore(action));
      leave();
    }, function (err) {
      if (T.root === root) leaving = false;
      failed(tri.verb(action), err);
    });
  }

  // threadStar stars or unstars the open thread: which is decided when the
  // request runs (s s stars then unstars), on the messages the pane showed
  // at the keypress, whatever a refetch draws there since. The phone's
  // More sheet passes what its item said and the pane it opened on
  // (snap: {verb, root, arts, msgids}), so a pick does what it said.
  function threadStar(snap) {
    snap = snap && snap.root ? snap : null;
    var root = snap ? snap.root : T.root, arts = snap ? snap.arts : T.items;
    if (!root || paneBusy() || sweepHolds()) return;
    var src = { account: root.dataset.account, msgids: snap ? snap.msgids : root.dataset.msgids };
    var action;
    enqueue(function () {
      var prev = threadState(arts);
      action = snap ? snap.verb : prev.flagged ? 'unstar' : 'star';
      return tag(action, tri.tagArgs(action, src, 'thread', phone)).then(function (resp) {
        applyResp(resp, arts);
        wroteOpen(src.account, root.dataset.thread, resp);
        // The phone's pane drawn again since the press: its copy too.
        if (snap && T.root && T.root !== root && T.root.dataset.thread === root.dataset.thread && T.root.dataset.account === root.dataset.account) applyResp(resp, T.items);
        syncRow(root, arts, src.msgids);
        done(action, remember(resp, root.dataset.account, root.dataset.thread, prev), subjectOf(root.querySelector(':scope > h1')));
        if (action === 'unstar') starredChanged();
      }, function (err) {
        failed(tri.verb(action), err);
      });
    }).catch(function (err) { fail(tri.verb(action || 'star'), err); });
  }

  function threadUnread() {
    var root = T.root, arts = T.items, a = cur(T);
    if (!root || !a || paneBusy() || sweepHolds()) return;
    enqueue(function () {
      var prev = threadState(arts);
      return tag('unread', { account: root.dataset.account, ids: a.dataset.msgid }).then(function (resp) {
        applyResp(resp, arts);
        wroteOpen(root.dataset.account, root.dataset.thread, resp);
        syncRow(root, arts);
        done('unread', remember(resp, root.dataset.account, root.dataset.thread, prev), subjectOf(root.querySelector(':scope > h1')));
      }, function (err) {
        failed('Mark unread', err);
      });
    }).catch(function (err) { fail('Mark unread', err); });
  }

  // readOnOpen: opening a thread reads what it showed. Not on the undo stack
  // (the server doesn't return an id for it either); z undoes what you did,
  // not what looking did.
  function readOnOpen() {
    var root = T.root, arts = T.items;
    var ids = root && root.dataset.unreadIds;
    if (!ids || !ids.trim()) return;
    var args = { account: root.dataset.account, ids: ids };
    enqueue(function () {
      return tag('read', args);
    }).then(function (resp) {
      applyResp(resp, arts);
      wroteOpen(args.account, root.dataset.thread, resp);
      syncRow(root, arts);
    }, function (err) {
      failed('Mark read', err);
    });
  }

  // ---- undo ---------------------------------------------------------------

  // undo takes back the newest entry (z), or with id (the phone's toast)
  // that entry alone: if it is gone, nothing.
  function undo(id) {
    if (sweepHolds()) return;
    var only = typeof id === 'string' ? id : null;
    // Whose it is, as far as it is known at the ask (the phone's is by id,
    // so it is): its row's star may come back with the answer (stirring).
    var mine = only ? tri.take(loadStack(), only).entry || pageUndos[only] : tri.pop(loadStack()).entry;
    var settle = mine && !mine.sweep ? stir(mine.account, mine.thread) : function () {};
    enqueue(function () {
      var p = only ? tri.take(loadStack(), only) : tri.pop(loadStack());
      var e = p.entry || (only && pageUndos[only]) || null;
      if (!e) { flash('Nothing to undo'); return; }
      delete pageUndos[e.id];
      if (e.sweep) return undoSweep(e);
      if (p.entry) saveStack(p.stack);
      return tag('undo', { id: e.id }).then(function (resp) {
        wroteOpen(e.account, e.thread, resp);
        if (resp.undid === 'attention' || resp.undid === 'rule') { attnUndone(e, resp); return; }
        if (L.root) { undoOnList(e); sectionsMoved(); }
        if (T.root && e.thread === T.root.dataset.thread && e.account === T.root.dataset.account) {
          applyResp(resp, T.items);
        }
        if (e.action === 'star' || e.action === 'unstar') starredChanged();
        flash('Undid ' + e.action);
        stripSync();
      }, function (err) {
        if (err && err.spent) { refetchAll(); flash(tri.NOTHING_LEFT); return; }
        switch (tri.undoOutcome(err.status, err.undo)) {
          case 'gone': flash('Nothing to undo (the server no longer has it)', 'error'); return;
          case 'dropped': failed('Undo', err); return; // for good: what's under it is next
        }
        saveStack(tri.push(loadStack(), e)); // e.g. still locked: z can try again
        if (touch) pageUndo(e);
        fail('Undo', err);
      });
    }).then(settle, settle);
  }

  // undoSweep takes a sweep back as one undo: each account's trash or
  // archive, newest first, as z takes back any one. The stored entry
  // loses each part as its outcome is known, so a page left midway keeps
  // exactly the parts not yet tried, and nothing tried is sent again by
  // itself; a part the server can't do yet (tri.undoOutcome's later) stays
  // for the next undo. Each part that didn't come back is named, and so is
  // each account whose archive the server's ring forgot (lost).
  function undoSweep(e) {
    inPlace = true;
    var results = [], left = e.sweep.slice();
    function settle(part) {
      saveStack(tri.sweepDrop(loadStack(), e.id, part.id));
      left = left.filter(function (p) { return p !== part; });
    }
    return e.sweep.slice().reverse().reduce(function (chain, part) {
      return chain.then(function () {
        return tag('undo', { id: part.id }).then(function () {
          results.push({ account: part.account, action: part.action, outcome: 'done' });
          settle(part);
        }, function (err) {
          if (err && err.uncertain) refetchAt(err);
          var o = err && err.spent ? 'spent' : tri.writeOutcome(err);
          var again = o === 'failed' && tri.undoOutcome(err.status, err.undo) === 'later';
          results.push({ account: part.account, action: part.action, outcome: o, why: o === 'failed' ? failWhy(err) : '', again: again });
          if (!again) settle(part);
        });
      });
    }, Promise.resolve()).then(function () {
      var rest = null;
      if (left.length) {
        rest = {};
        Object.keys(e).forEach(function (k) { rest[k] = e[k]; });
        rest.sweep = left;
        if (touch) pageUndo(rest);
      }
      listMoved(true);
      var bad = (e.lost && e.lost.length) || results.some(function (r) { return r.outcome !== 'done'; });
      sweepSaid(tri.sweepUndoLine(results, e.lost), bad ? 'error' : '', rest ? rest.id : '');
      stripSync();
    });
  }

  // ---- attention (attn.js; docs/attention.md "Correction") ---------------
  // m corrects the cursor row's thread (list) or the open thread, only
  // where the server sorted it (data-attn: its account's attention on and
  // healthy); anywhere else it does nothing. The identity is taken on the
  // keydown, the frame's message included, and the chooser keeps it;
  // nothing is resolved later.

  function attnIdent(kind, ident) {
    if (kind === 'list') {
      var row = cur(L);
      if (!row || !row.dataset.attn) return null;
      var subj = row.querySelector('.subject');
      return {
        kind: 'list', el: row, account: row.dataset.account, thread: row.dataset.thread, ids: row.dataset.msgids,
        msgid: row.dataset.attnMsg || '', level: row.dataset.attn, by: row.dataset.attnBy, subject: subj ? subj.textContent : '',
      };
    }
    var root = T.root;
    if (!root || !root.dataset.attn || paneBusy()) return null;
    var framed = ident && ident.root === root ? ident.article : null;
    var a = framed || cur(T);
    var raw = Pneu.attn.senderOf(root.dataset.attnIds, framed && unpath(framed.dataset.msgid), a && unpath(a.dataset.msgid));
    var article = null;
    T.items.forEach(function (x) { if (unpath(x.dataset.msgid) === raw) article = x; });
    var h = root.querySelector(':scope > h1 > .subject');
    return {
      kind: 'thread', el: root, article: article, account: root.dataset.account, thread: root.dataset.thread, ids: root.dataset.attnIds,
      msgid: raw ? encodeURIComponent(raw) : '', level: root.dataset.attn, by: root.dataset.attnBy, subject: h ? h.textContent : '',
    };
  }

  // unpath is a data-msgid (url.PathEscape'd) as the raw id.
  function unpath(s) {
    try { return decodeURIComponent(String(s)); } catch (e) { return String(s); }
  }

  // attnLive: what ident was bound to is still what the page shows.
  function attnLive(id) {
    if (!id.el || !id.el.isConnected) return false;
    if (id.kind === 'list') return L.items.indexOf(id.el) >= 0;
    return id.el === T.root && (!id.article || id.article.isConnected);
  }

  function attnChoose(e, kind, ident) {
    if (e && e.repeat || !Pneu.attn || !Pneu.actions || sweepHolds()) return;
    var id = attnIdent(kind, ident);
    if (!id) return;
    var back = document.activeElement;
    Pneu.attn.open(id, e, {
      live: attnLive,
      set: attnSet,
      rule: attnRule,
      flash: flash,
      linkText: function (out) { return lk && out ? lk.reachText(out, linkInfo) : null; },
      onClose: function () {
        if (back && back.isConnected && back.focus) back.focus({ preventScroll: true });
        if (touch) touchReleased();
      },
    });
  }

  // attnMark shows the thread's attention at its title's end, quietly:
  // "later · by you". The phone draws no mark (docs/phone-native.md "The
  // strip, for the thumb"): there it draws the strip again, whose own mark
  // and More sheet read the page.
  function attnMark(root) {
    if (root && root === T.root) stripSync();
    if (touch) return;
    var h1 = root && root.querySelector(':scope > h1');
    if (!h1 || !Pneu.attn) return;
    var m = h1.querySelector(':scope > .attn');
    var text = Pneu.attn.mark(root.dataset.attn, root.dataset.attnBy);
    if (!text) { if (m) m.remove(); return; }
    if (!m) {
      m = document.createElement('span');
      m.className = 'attn';
      h1.insertBefore(m, h1.querySelector(':scope > .here'));
    }
    if (m.textContent !== text) m.textContent = text;
    m.dataset.level = root.dataset.attn;
  }

  // setAttn puts level (and who decided) on a row or a thread and the
  // other's twin in the split, keeping the title's mark.
  function setAttn(account, thread, level, by) {
    var row = rowFor({ account: account, thread: thread });
    var root = T.root && T.root.dataset.account === account && T.root.dataset.thread === thread ? T.root : null;
    [row, root].forEach(function (n) {
      if (!n || !n.dataset.attn) return;
      n.dataset.attn = level;
      n.dataset.attnBy = by;
    });
    if (root) attnMark(root);
  }

  // attnSet is act 1: the thread's own level. On a list the row leaves
  // when its level isn't the list's (Later off Inbox, as archive does); a
  // sectioned Inbox is taken again, the row's section moved.
  function attnSet(id, level) {
    if (Pneu.attn.splitIds(id.ids).length > Pneu.attn.MAX_IDS) return; // the chooser never offers it
    var prev = { attn: id.level, by: id.by };
    var h = null;
    var row = id.kind === 'list' ? id.el : rowFor({ account: id.account, thread: id.thread });
    if (row && L.root && L.root.contains(row) && Pneu.attn.leaves(L.root.dataset.view, level)) {
      var i = L.items.indexOf(row);
      if (i >= 0) h = takeRow(i);
    }
    enqueue(function () {
      return write('/attention', function () { return Pneu.attn.body(id.account, id.ids, level); });
    }).then(function (resp) {
      wroteOpen(id.account, id.thread, resp);
      setAttn(id.account, id.thread, level, 'user');
      var undoable = remember(resp, id.account, id.thread, prev);
      flash(Pneu.attn.doneText(resp), '', undoable ? undoAction(undoable) : null, 0, { ico: toast.levelIcon(level), hold: toast.READ_MS });
      undoShown = undoable;
      if (sectioned() || whyShown()) listMoved();
    }, function (err) {
      if (h) unTake(h);
      fail('Attention', err);
    });
  }

  // attnRule is act 2: the rule from the preview's token. The engine's
  // pass moves the threads it reaches; their view event refreshes this
  // window's lists as any other's.
  function attnRule(id, p, level) {
    enqueue(function () {
      return write('/attention/rule', function () {
        var b = new URLSearchParams();
        b.set('token', p.token);
        b.set('level', level);
        return b.toString();
      });
    }).then(function (resp) {
      var undoable = remember(resp, id.account, id.thread, null);
      flash(Pneu.attn.doneText(resp, p), '', undoable ? undoAction(undoable) : null, 0, { ico: toast.levelIcon(level), hold: toast.READ_MS });
      undoShown = undoable;
      if (whyShown()) listMoved();
    }, function (err) {
      fail('Making the rule', err);
    });
  }

  // attnUndone follows z on a correction. Its rows aren't put back from
  // this page's copy: since the correction another window may have
  // archived one, or a later correction moved it. The list is fetched
  // again, whatever was restored or kept, and the thread with it.
  function attnUndone(e, resp) {
    var text = Pneu.attn.undoText(e.action, resp);
    if (L.root) reloadList(text);
    if (T.root && T.root.dataset.account === e.account && T.root.dataset.thread === e.thread) threadChanged();
    flash(text);
  }

  // reloadList brings the list up to the server: the split's, a sectioned
  // Inbox and Later's and Noise's in place, a list page by reloading (text
  // survives it).
  function reloadList(text) {
    if (sectioned() || whyShown()) { listMoved(); return; }
    if (split) { refreshList(); return; }
    if (primary !== 'list') return;
    if (touch) { phoneReload(text); return; }
    flashLater(text);
    location.reload();
  }

  function whenReady(fn) {
    return function (e) {
      if (tri) fn(e);
      else ready.then(function () { fn(e); });
    };
  }

  // ---- help ---------------------------------------------------------------

  // Grouped as SPEC.md groups the keys.
  var HELP = [
    ['Views', [
      ['1', 'Inbox'],
      ['2', 'Later'],
      ['3', 'Noise'],
      ['4', 'Starred'],
      ['5', 'Sent'],
      ['6', 'All (all mail but spam and trash)'],
      ['7', 'Spam'],
      ['8', 'Trash'],
    ]],
    ['Move', [
      ['j / k, ↓ / ↑', 'Next / previous row (list) · scroll 3 lines (thread)'],
      ['n / p', 'Next / previous message (thread)'],
      ['g / G', 'First / last row (list)'],
      ['> / <', 'Older / newer page (list)'],
      ['Space, ⇧Space', 'Page down / up (thread)'],
      ['Enter, o', 'Open thread (list) · Enter folds a message (thread)'],
      ['.', "Show / hide the message's quoted text (thread)"],
      ['u, Esc', 'Back to the list (Esc first leaves a field) · Esc on the list closes the thread, else leaves a search'],
    ]],
    ['Panes', [
      ['h, ←', 'Keys to the list'],
      ['l, →', 'Keys to the thread (opens the cursor row)'],
      ['Tab, ⇧Tab', 'Switch pane (not inside a mail body)'],
      ['+', 'Maximize the active pane · + again restores'],
      ['Ctrl+.', 'Replying: to the thread beside the draft, and back (so does Esc)'],
    ]],
    ['Act', [
      ['a', 'Archive'],
      ['A', 'Sweep the page, one undo: Noise trashes every thread, Later files each its usual way (Trash or Archive)'],
      ['t, #', 'Trash'],
      ['!', 'Mark as spam'],
      ['s', 'Star / unstar'],
      ['U', 'Mark unread'],
      ['m', 'Attention: 1–4 picks a level (now, today, later, noise) · s flips between the sender, always, and just this thread'],
      ['z', 'Undo'],
      ['S', 'Sync now'],
      ['r', 'Reply all (thread)'],
      ['R', 'Reply to sender (thread)'],
      ['F', 'Forward (thread)'],
      ['w, c', 'Write'],
      ['v', 'Open in Gmail (new tab)'],
      ['X', 'Unsubscribe (headers only) · y confirms'],
      ['o', "Open the message's link (shown as a chip)"],
      ['L', "Label the message's links · type a label to select, Enter opens, Esc closes"],
      ['f', 'View attachments (thread) · n/p step, d download, o open in tab, Esc closes'],
      ['/', 'Search · Enter searches, Esc cancels'],
      ['?', 'This help · Esc closes'],
    ]],
  ];
  var help = null;

  function toggleHelp() {
    if (!help) {
      help = document.createElement('dialog');
      help.id = 'keys';
      HELP.forEach(function (g) {
        var h = document.createElement('h2');
        h.textContent = g[0];
        var dl = document.createElement('dl');
        g[1].forEach(function (r) {
          if (VIEWS[r[0]] && ATTN_VIEWS[VIEWS[r[0]]] && !hasStation(r[0])) return; // no attention, no station
          if ((r[0] === 'm' || r[0] === 'A') && !hasView('/later')) return; // nothing sorted, nothing to correct or sweep
          var dt = document.createElement('dt');
          var kbd = document.createElement('kbd');
          kbd.textContent = r[0];
          dt.appendChild(kbd);
          var dd = document.createElement('dd');
          dd.textContent = r[1];
          dl.appendChild(dt);
          dl.appendChild(dd);
        });
        help.appendChild(h);
        help.appendChild(dl);
      });
      help.addEventListener('click', function () { help.close(); });
      document.body.appendChild(help);
    }
    if (help.open) { help.close(); return; }
    var info = help.querySelector('.syncinfo');
    if (info) info.replaceWith(syncDetails());
    else help.prepend(syncDetails());
    var foot = help.querySelector('.hintsfoot');
    if (foot) foot.remove();
    var n = learnedCount();
    if (n) {
      // Hints that stepped aside from the key bar come back from here.
      foot = el('p', 'hintsfoot', n + (n === 1 ? ' hint has' : ' hints have') + ' left the key bar as you learned ' + (n === 1 ? 'its key' : 'their keys') + '. ');
      var again = el('button', null, 'Show them again');
      again.type = 'button';
      again.addEventListener('click', resetHints);
      foot.appendChild(again);
      help.appendChild(foot);
    }
    help.showModal();
  }

  // ---- attachment viewer --------------------------------------------------
  // viewer.js shows one attachment at a time and steps through all of the
  // thread's that the server marked viewable (data-view). f opens the cursor
  // message's first, a plain click the one clicked; the link stays the real
  // /part URL for a modified click.

  function openViewer(link) {
    var links = Array.prototype.slice.call(T.root.querySelectorAll('.attachments a[data-view]'));
    var i = links.indexOf(link);
    if (i < 0 || !Pneu.viewer) return false;
    Pneu.viewer.open({
      items: links.map(function (a) {
        // A link without download= is one /part serves inline (thread.html).
        return { href: a.getAttribute('href'), name: a.textContent, kind: a.dataset.view, inline: !a.hasAttribute('download') };
      }),
      index: i, origin: origin, theme: frameTheme, loadMailFrame: loadMailFrame, askImages: askImages,
      onClose: function () {
        if (!T.root || !T.root.isConnected) return;
        T.root.focus({ preventScroll: true });
        setFocus('thread');
      },
    });
    return true;
  }

  function viewAttachments() {
    if (!T.root) return;
    var a = cur(T);
    var link = (a && a.querySelector('.attachments a[data-view]')) || T.root.querySelector('.attachments a[data-view]');
    if (!link) { flash('Nothing here to view'); return; }
    openViewer(link);
  }

  // ---- message actions (docs/actions.md) ---------------------------------
  // X, o and L bind to one message when the key is pressed and
  // keeps it: a key from inside a mail frame is that frame's message (its
  // listener carries the identity, paintMail); from the thread pane, the
  // cursor message, which must be expanded. actions.js does the rest.

  // identity is article's message: account, msgid (url.PathEscape'd, as
  // data-msgid carries it), and the elements it lives in, for cancelling.
  function identity(article) {
    var root = article.closest('main.thread');
    return {
      account: article.dataset.account || (root && root.dataset.account),
      msgid: article.dataset.msgid, article: article, root: root,
    };
  }

  // actionTarget is the message a key acts on: the frame's (ident), else the
  // cursor message if expanded; null (with a word why) otherwise.
  function actionTarget(ident) {
    if (ident) return ident.article && ident.article.isConnected && ident.root === T.root ? ident : null;
    var a = cur(T);
    if (!a || !a.dataset.msgid) return null;
    if (a.classList.contains('collapsed')) { flash('Expand the message first (Enter)'); return null; }
    return identity(a);
  }
  Pneu.actionTarget = actionTarget;

  function cancelActions() { if (Pneu.actions) Pneu.actions.cancel(); }
  function actionKeyup(e) {
    if (Pneu.actions) Pneu.actions.keyup(e);
    if (Pneu.attn) Pneu.attn.keyup(e);
  }

  function unsubscribe(e, ident) {
    if (e.repeat || !Pneu.actions || paneBusy()) return;
    var target = actionTarget(ident);
    if (!target) return;
    Pneu.actions.unsubscribe(target, e, {
      flash: flash,
      // linkText words a Pneu-Link outcome ('not-sent', 'unknown') for a
      // write (a POST) or a read; null on a server, or with none.
      linkText: function (out, write) {
        if (!lk || !out) return null;
        return write ? lk.failText(out, linkInfo) : lk.reachText(out, linkInfo);
      },
      archive: function (id) {
        if (!id.root || id.root !== T.root || !id.root.isConnected) { flash('That thread is no longer open'); return; }
        whenReady(function () { threadRemove('archive'); })();
      },
      onClose: function () {
        if (!T.root || !T.root.isConnected) return;
        T.root.focus({ preventScroll: true });
        setFocus('thread');
      },
    });
  }

  // o opens the message's declared link, the one its chip shows: only an
  // expanded message whose chip is rendered (the chip is the preview; no
  // dialog follows), and only while the chip is in view: an o with it
  // scrolled away brings it into view instead, and a later o opens
  // (actions.js primary). The URL is checked again as it opens.
  function primaryLink(e, ident) {
    if (e.repeat || !Pneu.actions || paneBusy()) return;
    var target = actionTarget(ident);
    if (!target) return;
    openChip(target.article, e, target.root);
  }

  // openChip: e is the o keydown, or null for a click on the chip (which
  // is on screen to be clicked).
  function openChip(article, e, root) {
    var c = article.querySelector(':scope > header > .cta');
    if (!c || article.classList.contains('collapsed') || !c.getClientRects().length) {
      flash('No link on this message');
      return;
    }
    var r;
    if (e) {
      var p = Pneu.actions.primary(c, e, paneBounds(root || article.closest('main.thread')));
      if (p.act === 'none') return;
      if (p.act === 'reveal') { flash('The link is in the chip · o again opens it'); return; }
      r = p.check;
    } else {
      r = Pneu.actions.openAction(c);
    }
    if (r.ok) flash('Opened ' + Pneu.actions.destination(r.url));
    else if (r.stale) {
      // A guess that no longer stands opens nothing; guess again, so the
      // chip shows what the body holds now.
      flash('Not opened: ' + r.reason, 'error');
      var div = article.querySelector('.body[data-kind=html]'), m = div && div.__mail;
      if (m) guessLink(article, m);
      else guessText(article);
    } else flash('Refused for safety: ' + r.reason, 'error');
  }

  // paneBounds is what of the thread pane shows: its rect ∩ the viewport,
  // less every piece of app chrome that is sticky or fixed and overlaps it,
  // in either layout: the #accounts strip (sticky when narrow), the split's
  // sticky thread title, the key bar (actions.js usable). o and L both use
  // it.
  function paneBounds(root) {
    var covers = [];
    var chrome = document.querySelectorAll('body > *:not(#hints):not(dialog), main.thread > h1');
    Array.prototype.forEach.call(chrome, function (el) {
      var pos = getComputedStyle(el).position;
      if ((pos === 'sticky' || pos === 'fixed') && el.getClientRects().length) covers.push(el.getBoundingClientRect());
    });
    return Pneu.actions.usable(root.getBoundingClientRect(),
      { left: 0, top: 0, right: window.innerWidth, bottom: window.innerHeight }, covers);
  }

  // L labels the links of the message's body where they show, over its
  // frame, clipped to the thread pane and the viewport above the key bar.
  function linkHints(e, ident) {
    if (e.repeat || !Pneu.actions || paneBusy()) return;
    var target = actionTarget(ident);
    if (!target) return;
    var frame = target.article.querySelector('.body[data-kind=html] iframe.mail');
    if (!frame || !frame.contentDocument) { flash('No links to label'); return; }
    Pneu.actions.hints(target, e, {
      frame: frame,
      bounds: paneBounds(target.root),
      status: statusNode,
      statusBox: function () { return statusEl; },
      flash: flash,
      onClose: function () {},
    });
  }

  // ---- reply / compose ----------------------------------------------------
  // The compose page itself is compose.js; these only navigate to it.

  function reply(all) { return answer(all ? 'reply-all' : 'reply'); }

  // answer opens the card or page that answers the selected message:
  // verb is 'reply', 'reply-all' or 'forward'.
  function answer(verb) {
    return function () {
      var url = answerURL(cur(T), verb);
      if (!url || paneBusy()) return;
      if (!touch && verb !== 'forward') keepPlace(cur(T)); // a forward has no thread beside it
      openCompose(url);
    };
  }

  // answerURL is that page's path for message a, or '' with none.
  function answerURL(a, verb) {
    if (!a || !a.dataset.msgid) return '';
    // data-msgid is already url.PathEscape'd by the server.
    return (verb === 'forward' ? '/forward/' : '/reply/') + encodeURIComponent(a.dataset.account || T.root.dataset.account) +
      '/' + a.dataset.msgid + (verb === 'reply-all' ? '?all=1' : '');
  }

  // replyVerb is what the strip's Reply does for the message the desk's r
  // answers: 'reply-all', 'reply', or '' with no message.
  function replyVerb() {
    var a = cur(T);
    return a && a.dataset.msgid ? touch.replyVerb('replyAll' in a.dataset) : '';
  }

  // openCompose goes to compose; on the phone, to its card, which rises
  // from this page (compose.js openCard).
  function openCompose(url) {
    if (touch && Pneu.compose && Pneu.compose.openCard) Pneu.compose.openCard(url);
    else location.href = url;
  }

  // ---- open in Gmail -----------------------------------------------------
  // v opens the Gmail escape hatch in a new tab: on a list row, /gmail/ (the
  // server redirects to the thread's newest message; the row doesn't carry a
  // Gmail id); on a thread, the selected message's link, or the newest one's.

  function openGmail() {
    var href = null;
    var kind = activeKind();
    if (kind === 'list') {
      var row = cur(L);
      href = row && row.dataset.gmail;
    } else if (kind === 'thread') {
      // The link is a key, not a control: each article carries data-gmail
      // (the newest one is the thread's fallback).
      var art = cur(T);
      if (!art || !art.dataset.gmail) {
        var all = T.root.querySelectorAll('article.message[data-gmail]');
        art = all.length ? all[all.length - 1] : null;
      }
      href = art && art.dataset.gmail;
    }
    if (!href) { flash('No Gmail link for this thread', 'error'); return; }
    window.open(href, '_blank', 'noopener');
  }

  // compose opens a blank message from the open thread's account (the
  // split's pane counts); a list mixes accounts, so the server picks its first.
  function compose() {
    var acct = T.root && T.root.dataset.account;
    openCompose('/compose' + (acct ? '?account=' + encodeURIComponent(acct) : ''));
  }

  // ---- keys ---------------------------------------------------------------
  // One map per page kind, then global (consulted after it, and alone on the
  // compose page, whose fields otherwise own the keyboard: Escape blurs,
  // below; Ctrl+Enter sends, compose.js).

  // VIEWS: each key's view (server.go navViews). Later and Noise
  // (ATTN_VIEWS) go only where the tube has their station: some account
  // has attention on. Nothing finds a view by its digit but the key that
  // names it: ask by the view (hasView, keyOf).
  var VIEWS = { 1: '/', 2: '/later', 3: '/noise', 4: '/starred', 5: '/sent', 6: '/all', 7: '/spam', 8: '/trash' };
  var ATTN_VIEWS = { '/later': true, '/noise': true };

  function hasStation(key) { return !!document.querySelector('#tube a[data-station="' + key + '"]'); }
  function keyOf(view) {
    for (var k in VIEWS) if (Object.prototype.hasOwnProperty.call(VIEWS, k) && VIEWS[k] === view) return k;
    return null;
  }
  function hasView(view) { var k = keyOf(view); return !!k && hasStation(k); }

  function goView(e) {
    if (ATTN_VIEWS[VIEWS[e.key]] && !hasStation(e.key)) return;
    location.assign(VIEWS[e.key]);
  }

  // S: POST /sync queues a sync on every account; the mark breathes from
  // the keypress until those syncs end, a toast says what came of them
  // (answer, below), and the SSE `view`
  // event re-renders the list if the pull brought anything.
  function syncNow() {
    answerAsk();
    postSync(true).then(function (data) {
      // The phone's answer names what was queued (sync.go): an account
      // the server held off gets no Checking…, and with none queued the
      // line says when it may.
      if (!phone || !data || !Array.isArray(data.queued)) return;
      lineAskedOnly(data.queued);
      answerLost();
      if (!data.queued.length) flash(tri.spacedLine(data.wait));
    }).catch(function (err) { answerDrop(); fail('Sync', err); });
  }

  // postSync asks for a sync; shown (R) puts Checking… on the line until
  // the syncs it asked for end. Any other request is quiet.
  function postSync(shown) {
    if (shown) lineAsk();
    return fetch('/sync', { method: 'POST', credentials: 'same-origin', headers: writeHeaders({ Accept: 'application/json' }) })
      .then(function (res) {
        return res.json().catch(function () { return null; }).then(function (data) {
          if (!res.ok || !data || !data.ok) throw tagError(res, data);
          return data;
        });
      })
      .catch(function (err) { if (shown) lineAsked(); throw err; });
  }

  // Coming back to the window asks for a sync, so mail the phone just
  // announced shows up a moment later (an idle sync is about a second)
  // instead of on the next tick; quietly, like the scheduled ones.
  // A blur that only moved focus into a mail frame isn't leaving: the
  // document still has focus. A launch is `pneu open`'s, over the control
  // socket. At most one request per RETURN_SYNC_GAP; the age refreshes
  // every time.
  var RETURN_SYNC_GAP = 20000;
  var away = false;
  var returnSyncAt = 0;

  function leftWindow() {
    setTimeout(function () {
      if (document.hidden || !document.hasFocus()) away = true;
    }, 0);
  }

  function returnedToWindow() {
    if (!away || document.hidden) return;
    away = false;
    renderLine();
    if (Date.now() - returnSyncAt < RETURN_SYNC_GAP) return;
    returnSyncAt = Date.now();
    postSync(false).catch(function () { /* the next tick, or R, tries again */ });
  }

  // The phone's return is resume.js's: a sync only after the new
  // stream's hello (phoneBack).
  if (!phone) {
    window.addEventListener('blur', leftWindow);
    window.addEventListener('focus', returnedToWindow);
    document.addEventListener('visibilitychange', function () {
      if (document.hidden) leftWindow();
      else returnedToWindow();
    });
  }

  // phoneBack is the phone's load or return, once the stream it opened
  // has said hello and the page has reconciled from it: the line, and the
  // sync the desk's return (or `pneu open`) asks for, quietly. At most one
  // per RETURN_SYNC_GAP across the app's pages (sessionStorage), since on
  // the phone every page load is one, counted only once the server
  // answered (resume.js syncer).
  var PHONE_SYNC_KEY = 'pneu:phone-sync';
  var phoneSync = phone && Pneu.resume ? Pneu.resume.syncer({
    last: function () { return Number(storage(function (s) { return s.getItem(PHONE_SYNC_KEY); })) || 0; },
    ack: function (t) { storage(function (s) { s.setItem(PHONE_SYNC_KEY, String(t)); }); },
    post: function () {
      return postSync(false).then(function (data) {
        return { queued: !!(data && Array.isArray(data.queued) && data.queued.length), wait: data && data.wait };
      });
    },
    later: function (f, ms) { return setTimeout(f, ms); },
    now: Date.now,
  }, RETURN_SYNC_GAP) : null;
  function phoneBack() {
    renderLine();
    if (phoneSync) phoneSync();
  }

  // unsettled: on the phone, the page is hidden or its stream hasn't said
  // hello since it came back, and a refresh armed before then waits for
  // it (resume.js settled): the hello decides what is stale.
  function unsettled() { return !!(resume && !resume.settled()); }

  var keys = (Pneu.keys = {
    list: {
      j: move(L, 1),
      k: move(L, -1),
      // Esc closes the thread pane; with none open, it leaves a search.
      Escape: function () { if (split && (T.root || T.pending)) closePane(); else leaveSearch(); },
      Enter: openRow,
      o: openRow,
      g: function () { select(L, 0, undefined, 'glide'); },
      G: function () { select(L, L.items.length - 1, undefined, 'glide'); },
      '>': whenReady(page(1)),
      '<': whenReady(page(-1)),
      a: whenReady(function () { listRemove('archive'); }),
      A: whenReady(sweepAll),
      '#': whenReady(function () { listRemove('trash'); }),
      t: whenReady(function () { listRemove('trash'); }),
      '!': whenReady(function () { listRemove('spam'); }),
      s: whenReady(function () { listToggle(function (row) { return row.classList.contains('flagged') ? 'unstar' : 'star'; }); }),
      U: whenReady(function () { listToggle(function () { return 'unread'; }, true); }),
      v: openGmail,
      m: function (e) { attnChoose(e, 'list'); },
    },
    thread: {
      j: scrollThread(1),
      k: scrollThread(-1),
      n: step(1),
      p: step(-1),
      u: backToList,
      Escape: backToList,
      Enter: function () { if (cur(T)) toggle(cur(T)); },
      a: whenReady(function () { threadRemove('archive'); }),
      '#': whenReady(function () { threadRemove('trash'); }),
      t: whenReady(function () { threadRemove('trash'); }),
      '!': whenReady(function () { threadRemove('spam'); }),
      s: whenReady(threadStar),
      U: whenReady(threadUnread),
      r: reply(true),
      R: reply(false),
      F: answer('forward'),
      v: openGmail,
      f: viewAttachments,
      X: unsubscribe,
      o: primaryLink,
      L: linkHints,
      '.': toggleQuotes,
      m: function (e, ident) { attnChoose(e, 'thread', ident); },
    },
    // The thread beside a reply: reading only. What writes, or leaves the
    // draft for another, isn't here, so a stray key can't.
    beside: {
      j: scrollThread(1),
      k: scrollThread(-1),
      n: step(1),
      p: step(-1),
      h: toDraft,
      u: toDraft,
      Escape: toDraft,
      Enter: function () { if (cur(T)) toggle(cur(T)); },
      v: openGmail,
      f: viewAttachments,
      o: primaryLink,
      L: linkHints,
      '.': toggleQuotes,
    },
    // Consulted after the active pane's map. On a page with no pane
    // (compose) only ANYWHERE applies: its fields and buttons own the rest.
    global: {
      1: goView, 2: goView, 3: goView, 4: goView, 5: goView, 6: goView, 7: goView, 8: goView,
      S: syncNow,
      '?': toggleHelp,
      '/': openSearch,
      z: whenReady(undo),
      c: compose,
      w: compose,
      h: function () { toPane('list'); },
      l: function () { toPane('thread'); },
      Tab: function (e) { cycle(e.shiftKey ? -1 : 1); },
      '+': toggleMax,
    },
  });
  var ANYWHERE = { 1: true, 2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, S: true, '?': true };
  // The arrows are hjkl.
  var ARROWS = { ArrowLeft: 'h', ArrowDown: 'j', ArrowUp: 'k', ArrowRight: 'l' };

  Pneu.selection = function () {
    var k = activeKind();
    return k === 'list' ? cur(L) : k === 'thread' ? cur(T) : null;
  };

  // ident: the message whose mail frame the key was typed in (paintMail).
  function onKey(e, ident) {
    lastKey = Date.now();
    // The key that confirmed a correction, held: dropped until its keyup.
    if (Pneu.attn && Pneu.attn.swallow(e)) return;
    // While an X preview loads, or link hints are up, the session takes
    // every key (Esc cancels), so nothing falls through to archive or reply
    // (docs/actions.md).
    if (Pneu.actions && Pneu.actions.pendingKey(e)) return;
    if (help && help.open) {
      // The modal owns the keyboard; Esc closes it natively.
      if (e.key === '?') { e.preventDefault(); help.close(); }
      return;
    }
    if (document.querySelector('dialog[open]')) return; // any other modal owns it too
    if (B && e.key === '.' && e.ctrlKey && !e.metaKey && !e.altKey && !e.isComposing && !e.defaultPrevented) {
      e.preventDefault();
      // From a mail frame it is the thread that has the keys.
      if (!e.repeat) (reading() || (e.target && e.target.ownerDocument !== document) ? toDraft : toThread)();
      return;
    }
    if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return;
    if (B && B.stop && reading()) B.stop(); // the reader moves the thread from here
    var t = e.target;
    var inFrame = !!(t && t.ownerDocument && t.ownerDocument !== document);
    // A key typed inside a mail frame: the thread pane has the keys.
    if (split && T.root && inFrame) setFocus('thread');
    // Tab is the browser's on a reply: it walks the fields.
    if (e.key === 'Tab' && B) return;
    // Tab inside a mail frame walks its links, as the browser does; on the
    // phone Tab is always the browser's (a keyboard reaches a row's Actions).
    if (e.key === 'Tab' && (inFrame || touch)) return;
    if (t && t.nodeType === 1 && t.closest('input, textarea, select, [contenteditable]')) {
      if (e.key === 'Escape') t.blur();
      return;
    }
    var own = Object.prototype.hasOwnProperty;
    var key = own.call(ARROWS, e.key) ? ARROWS[e.key] : e.key;
    var kind = reading() ? 'beside' : activeKind();
    var map = kind ? keys[kind] : null;
    var fn = map && own.call(map, key) && map[key];
    if (typeof fn !== 'function' && ((kind && !B) || own.call(ANYWHERE, key))) fn = own.call(keys.global, key) && keys.global[key];
    if (typeof fn !== 'function') return;
    // Enter on a focused link, button or quote fold keeps its native meaning.
    if (e.key === 'Enter' && t && t.nodeType === 1 && t.closest('a, button, summary')) return;
    e.preventDefault();
    if (phone && kind === 'list' && fn === map[key]) setKeyed(true);
    if (L.cursor) L.cursor.settle(); // a new key finishes the list's motion: it acts on the end state
    fn(e, ident);
    learnKey(kind, key); // the hint for a key used often enough steps aside
  }

  document.addEventListener('keydown', function (e) { onKey(e); });
  document.addEventListener('keyup', actionKeyup);

  // ---- changes: view generation -------------------------------------------
  // Every write that changes what lists or threads show, from any window, a
  // send, or a sync that pulled something, is a `view` event (view.go); each
  // /events stream opens with `hello`, where the server is now. A list
  // reloads when either says it is behind, unless you were typing or a tag
  // request was in flight or answered in the last two seconds; then it
  // waits for a quiet moment. Selection and the status line survive the
  // reload. In the split the list pane re-renders in place instead
  // (loadList): the cursor stays on its thread, or its slot. The open
  // thread is fetched again when the event names it, in place, keeping its
  // cursor, folds and scroll, or, while you are in the middle of something
  // in it, marked "changed elsewhere" until you're done. This window's own
  // write, once applied from its answer, is skipped: the row it just
  // removed doesn't come back under the cursor. `syncing`/`sync` only
  // drive the status line.

  // One connection per page, every page: `view` and `hello` refresh what is
  // showing, `theme` restyles it.
  var events = null;
  var reloadTimer = 0;

  // touchHolds: on the phone, something a finger is in the middle of (a
  // finger down anywhere on the page, a search being typed, the views, a
  // row's sheet, the attention chooser, a swiped row on its way back, a
  // pull and the mark it moves)
  // that the list drawn again would take away. A reload or a refresh
  // waits for it to close (touchReleased), and then for the write that
  // close may have started, as after a key.
  var touchDeferred = false;
  var fingers = { ids: Object.create(null), n: 0 }; // below
  function touchHolds() {
    if (!touch) return false;
    if (fingers.n > 0 || touch.active() || (swipes && swipes.on()) || (pulls && pulls.holds())) return true;
    return !!document.querySelector('dialog#find[open], dialog#views[open], dialog#attn[open], dialog#notify[open]');
  }
  // own: what ended was the mark's motion, or a pull's or a row's way back,
  // not a touch a write may follow, so nothing more is waited for.
  function touchReleased(own) {
    if (touchHolds() || !(touchDeferred || reloadWanted || sectionsWanted())) return;
    if (sectionsWanted()) touchDeferred = true;
    if (own !== true) lastKey = Date.now();
    if (touchDeferred) {
      touchDeferred = false;
      setTimeout(function () { if (split || maxed || sectionsWanted()) refreshList(); else reloadWhenQuiet(); }, 0);
    }
    if (reloadWanted) setTimeout(reloadSoon, 0);
  }

  // fingers: the phone's touch pointers down on the page now, each from
  // its pointerdown to its pointerup or pointercancel. A tap's own click
  // comes after its pointerup, so nothing a tap does finds itself held. A
  // first finger down (isPrimary) starts the count afresh, and a page
  // hidden or left lets every finger go, so a lift the page never heard
  // of holds nothing for long.
  if (touch) {
    var letGo = function () {
      if (!fingers.n) return;
      fingers.ids = Object.create(null);
      fingers.n = 0;
      touchReleased();
    };
    document.addEventListener('pointerdown', function (e) {
      if (e.pointerType !== 'touch') return;
      if (e.isPrimary) { fingers.ids = Object.create(null); fingers.n = 0; }
      if (fingers.ids[e.pointerId]) return;
      fingers.ids[e.pointerId] = true;
      fingers.n++;
    }, true);
    var lift = function (e) {
      if (!fingers.ids[e.pointerId]) return;
      delete fingers.ids[e.pointerId];
      fingers.n--;
      if (!fingers.n) touchReleased();
    };
    document.addEventListener('pointerup', lift, true);
    document.addEventListener('pointercancel', lift, true);
    document.addEventListener('visibilitychange', function () { if (document.hidden) letGo(); });
    window.addEventListener('pagehide', letGo);
    window.addEventListener('blur', letGo);
  }

  // phoneReload is every reload of the phone's page but the user's own
  // navigation: text, if any, is said now, and the page reloads, carrying
  // the toast (its Undo for the time left), once no finger is in the middle
  // of something (touchReleased) and writes have gone quiet, as
  // reloadWhenQuiet waits.
  var reloadWanted = false, reloadSoonTimer = 0;
  function phoneReload(text) {
    if (text) flash(text);
    reloadWanted = true;
    reloadSoon();
  }
  function reloadSoon() {
    clearTimeout(reloadSoonTimer);
    if (!reloadWanted || touchHolds() || advancing) return;
    var wait = Math.max(lastKey, lastTag) + 2000 - Date.now();
    if (inflight > 0) wait = Math.max(wait, 500);
    if (wait > 0) { reloadSoonTimer = setTimeout(reloadSoon, wait); return; }
    reloadWanted = false;
    carryFlash();
    location.reload();
  }
  var heldViews = []; // this window's own events, waiting on its writes (onView)

  // openRef is the thread the pane shows, or is opening.
  function openRef() {
    var m = T.pending && /^\/t\/([^/]+)\/([^/?#]+)/.exec(T.pending);
    if (m) return { account: tri.decodeId(m[1]), thread: m[2] };
    return T.root ? { account: T.root.dataset.account, thread: T.root.dataset.thread } : null;
  }

  function newlyConflicted(before, after, id) {
    var was = tri.take(before, id).entry, now = tri.take(after, id).entry;
    return !!(now && now.conflict && was && !was.conflict);
  }

  function onView(ev) {
    // A thread z would undo was written elsewhere since.
    var stack = loadStack();
    var marked = tri.undoConflicts(stack, ev, windowId);
    if (marked !== stack) {
      saveStack(marked);
      var shownUndo = statusEl && statusEl.classList.contains('show') ? statusUndo : null;
      if (touch) {
        // The phone's toast: the entry it names, if that one turned.
        if (shownUndo && newlyConflicted(stack, marked, shownUndo.id)) undoConflict(shownUndo.id, shownUndo.until);
      } else {
        var top = marked[marked.length - 1];
        if (top && top.conflict && !stack[stack.length - 1].conflict && undoShown && statusEl && statusEl.classList.contains('show')) undoConflict();
      }
    }
    var d = tri.viewDecision(ev, { id: windowId, applied: appliedGens, pending: inflight, open: openRef() });
    if (d.act === 'hold') { heldViews.push(ev); return; }
    if (d.act === 'skip') {
      L.label = tri.advance(L.label, ev);
      T.label = tri.advance(T.label, ev);
      return;
    }
    var at = { epoch: ev.epoch, gen: ev.gen };
    needList(at);
    if (d.thread) needThread(at);
  }

  // settleViews decides the held events once this window's writes settle.
  function settleViews() {
    var evs = heldViews;
    heldViews = [];
    evs.forEach(onView);
  }

  // setLink takes a client daemon's link view (hello's, or SSE `link`).
  function setLink(l) {
    if (!lk || !l || typeof l !== 'object') return;
    linkInfo = l;
    renderLine();
    renderAccounts(); // a client's reauth line differs
  }

  var helloSeen = false; // the document's first hello is in (tri.pullRefresh)
  var STATIONS_KEY = 'pneu:stations-reload'; // the epoch a tube mismatch last reloaded for

  // setLater sets Later's count from a status doc wherever the page shows
  // it: the tube's station, and on the phone the capsule and the views
  // sheet (docs/inbox.md, 6 "The phone"). A doc that can't say leaves
  // them as they are.
  function setLater(doc) {
    var c = tube ? tube.laterCount(doc) : null;
    if (!c) return;
    tube.setCount(keyOf('/later'), c);
    if (!touch) return;
    var w = touch.laterWords(c), n = document.getElementById('later-n'), say = document.getElementById('later-say'), ct = document.getElementById('later-ct'), to = document.getElementById('to-later');
    if (n) n.textContent = w.cap;
    if (to) to.toggleAttribute('data-unread', w.unread);
    if (ct) ct.toggleAttribute('data-unread', w.unread);
    if (say) say.textContent = w.label;
    if (ct) ct.replaceChildren.apply(ct, w.full ? [el('span', 'sr-only', ', threads '), document.createTextNode(w.full)].concat(w.tail ? [el('span', 'sr-only', w.tail)] : []) : []);
  }

  function onHello(h) {
    var tubeEl = document.getElementById('tube');
    if (tubeEl && tri.stationsMoved(h, hasView('/later'), storage(function (s) { return s.getItem(STATIONS_KEY); }))) {
      storage(function (s) { s.setItem(STATIONS_KEY, h.epoch); });
      if (touch) phoneReload();
      else location.reload();
      return;
    }
    if (h.link) setLink(h.link);
    setLater(h.status);
    heldViews = []; // hello counts them
    var first = !helloSeen;
    helloSeen = true;
    // The phone's page came back to the front (every return opens a new
    // stream): what the notifications sheet says is asked for again.
    if (notify && !first) notify.returned();
    (h.accounts || []).forEach(function (a) { accountEvent(a, first); });
    if (sectionsWanted()) refreshList(); // held off while the page was unsettled
    var at = tri.viewLabel(h.epoch, h.gen);
    if (!at) return;
    needList(at);
    if (openRef()) needThread(at);
  }

  // needList: the list must show at least at; reload it if it doesn't.
  // One still loading beside a thread checks when it lands (loadList).
  function needList(at) {
    if (!L.need || tri.behind(L.need, at)) L.need = at;
    if (L.root && tri.behind(L.label, L.need)) reloadWhenQuiet();
  }

  // needThread: the same for the open thread. One still opening checks
  // when it lands (show).
  function needThread(at) {
    if (!T.need || tri.behind(T.need, at)) T.need = at;
    if (!T.pending && T.root && tri.behind(T.label, T.need)) threadChanged();
  }

  // threadBusy: you are in the middle of something in the thread (a
  // dialog, an unsubscribe, link hints, a text selection) that a re-render
  // would take away.
  function threadBusy() {
    if (Pneu.actions && Pneu.actions.active && Pneu.actions.active()) return true;
    if (document.querySelector('dialog[open]')) return true;
    var sel = window.getSelection && window.getSelection();
    return !!(sel && !sel.isCollapsed && T.root && sel.anchorNode && T.root.contains(sel.anchorNode));
  }

  // threadChanged refetches the open thread now, or marks it changed
  // elsewhere and refetches once you're done.
  var changedTimer = 0;
  function threadChanged() {
    if (!T.root) return;
    if (!threadBusy()) { refetchThread(); return; }
    T.root.dataset.changed = '';
    clearInterval(changedTimer);
    changedTimer = setInterval(function () {
      if (!T.root || !('changed' in T.root.dataset)) { clearInterval(changedTimer); return; }
      if (!threadBusy()) { clearInterval(changedTimer); refetchThread(); }
    }, 1000);
  }

  // refetchThread renders the open thread again in place: new messages
  // come in, tags change, the cursor message, its folds and the scroll stay.
  // An open (show) wins over it. No read-on-open: a message marked unread
  // elsewhere stays unread.
  var refetchSeq = 0;
  function refetchThread() {
    var root = T.root, url = T.url;
    if (!root || !url || T.pending || unsettled()) return;
    var seq = ++refetchSeq, shownAt = showSeq;
    fetchMain(url, 'thread').then(function (got) {
      if (seq !== refetchSeq || shownAt !== showSeq || T.root !== root || T.pending) return;
      if (threadBusy()) { threadChanged(); return; } // something started meanwhile
      if (tri.predates(got.label, T.wrote)) { threadChanged(); return; }
      if (patchThread(root, got.main)) {
        T.label = got.label;
        stripSync();
        if (tri.behind(T.label, T.need)) threadChanged();
        return;
      }
      var open = Object.create(null), quotes = Object.create(null); // by Message-ID
      T.items.forEach(function (a) {
        open[a.dataset.msgid] = !a.classList.contains('collapsed');
        if (quoteFolds(a).some(function (d) { return d.open; })) quotes[a.dataset.msgid] = true;
      });
      var at = cur(T) && cur(T).dataset.msgid;
      var scroller = split ? root : document.scrollingElement;
      var top = scroller ? scroller.scrollTop : 0;
      Array.prototype.forEach.call(got.main.querySelectorAll('article.message'), function (a) {
        if (Object.prototype.hasOwnProperty.call(open, a.dataset.msgid)) a.classList.toggle('collapsed', !open[a.dataset.msgid]);
      });
      Array.prototype.forEach.call(got.main.querySelectorAll('article.message'), function (a) {
        var div = quotes[a.dataset.msgid] && a.querySelector('.body[data-kind=html]');
        if (div) div.__quotesOpen = true;
      });
      root.replaceWith(got.main);
      T.label = got.label;
      initThread(got.main);
      // After initThread took each message's signature: open is the page's.
      T.items.forEach(function (a) {
        if (quotes[a.dataset.msgid]) quoteFolds(a).forEach(function (d) { d.open = true; });
      });
      for (var i = 0; i < T.items.length; i++) {
        if (T.items[i].dataset.msgid === at) { select(T, i, false); break; }
      }
      scroller = split ? got.main : document.scrollingElement;
      if (scroller) scroller.scrollTop = top;
      stripSync();
      if (tri.behind(T.label, T.need)) threadChanged();
    }).catch(function () {
      // Gone, or the server is: say so, and try again on the next change.
      if (seq === refetchSeq && T.root === root) root.dataset.changed = '';
    });
  }

  // patchThread brings root up to main, the same thread fetched again, as
  // a Turbo morph would, keeping root itself. A message whose markup is
  // unchanged keeps its node and so its frame, which neither reloads nor
  // changes height; most refetches (a sync that brought mail elsewhere)
  // change nothing at all. The reader's place holds without restoring it:
  // nothing kept moves, and the browser's scroll anchoring covers a
  // message above that changes. false if it can't: kept messages would
  // have to move, or nothing is left.
  function patchThread(root, main) {
    var news = Array.prototype.slice.call(main.querySelectorAll('article.message'));
    if (!news.length) return false;
    news.forEach(function (a) { a.__sig = articleSig(a); });
    var ref = function (a) { return { id: a.dataset.msgid, sig: a.__sig }; };
    var plan = tri.threadPatch(T.items.map(ref), news.map(ref));
    if (!plan) return false;
    var olds = T.items, at = cur(T), kept = [], fresh = [];
    // Day dividers are the server's, between articles: taken out here and
    // put back from the new page once the articles are in place.
    root.querySelectorAll(':scope > .day').forEach(function (d) { d.remove(); });
    var first = olds[0] || null, prev = null;
    var items = plan.map(function (p, j) {
      var old = p.old >= 0 ? olds[p.old] : null, n = news[j];
      if (p.keep) {
        kept[p.old] = true;
        // The server's read and flagged; collapsed is the page's.
        old.classList.toggle('unread', n.classList.contains('unread'));
        old.classList.toggle('flagged', n.classList.contains('flagged'));
        ['.pos', 'time'].forEach(function (sel) {
          var was = old.querySelector(':scope > header > ' + sel), now = n.querySelector(':scope > header > ' + sel);
          if (was && now) was.textContent = now.textContent;
        });
        prev = old;
        return old;
      }
      if (old) n.classList.toggle('collapsed', old.classList.contains('collapsed'));
      if (prev) prev.after(n);
      else root.insertBefore(n, first);
      prev = n;
      fresh.push(n);
      return n;
    });
    olds.forEach(function (a, i) {
      if (kept[i]) return;
      if (hereRO) hereRO.unobserve(a);
      if (Pneu.actions) Pneu.actions.cancelFor(a);
      if (Pneu.attn) Pneu.attn.cancelFor(a);
      var m = mailOf(a);
      if (m && m.mark) { m.mark.stop(); m.mark = null; }
      a.remove();
    });
    var h = root.querySelector(':scope > h1 > .subject'), nh = main.querySelector(':scope > h1 > .subject');
    if (h && nh && h.textContent !== nh.textContent) h.textContent = nh.textContent;
    // The thread's own attributes are the server's (data-changed goes).
    Array.prototype.slice.call(root.attributes).forEach(function (attr) {
      if (!main.hasAttribute(attr.name)) root.removeAttribute(attr.name);
    });
    Array.prototype.forEach.call(main.attributes, function (attr) {
      if (root.getAttribute(attr.name) !== attr.value) root.setAttribute(attr.name, attr.value);
    });
    attnMark(root);
    T.items = items;
    news.forEach(function (n, j) {
      var d = n.previousElementSibling;
      if (d && d.classList.contains('day')) items[j].before(d.cloneNode(true));
    });
    fresh.forEach(initArticle);
    if (hereRO) fresh.forEach(function (a) { hereRO.observe(a); });
    var i = at ? items.indexOf(at) : -1;
    if (i >= 0) T.sel = i; // the same node, still selected
    else {
      var gone = at ? olds.indexOf(at) : -1;
      for (var k = 0; at && k < items.length; k++) {
        if (items[k].dataset.msgid === at.dataset.msgid) { gone = k; break; }
      }
      T.sel = -1;
      select(T, Math.max(gone, 0), false);
    }
    syncKeybar();
    if (B) syncHere();
    return true;
  }

  function reloadWhenQuiet() {
    clearTimeout(reloadTimer);
    reloadTimer = 0;
    if (unsettled()) return;
    if (touchHolds()) { touchDeferred = true; return; } // run when it closes (touchReleased)
    if (split || maxed || inPlace) { refreshList(); return; }
    var wait = Math.max(lastKey, lastTag) + 2000 - Date.now();
    if (inflight > 0) wait = Math.max(wait, 500);
    if (wait <= 0 && !searching()) {
      if (primary === 'list') {
        carryFlash();
        if (mo && L.shown) mo.stash(L.shown.url, L.shown.keys); // the reload tells new mail by it
        answerStash();
        location.reload();
      } else refreshList(); // a sectioned Inbox's change it held off
      return;
    }
    reloadTimer = setTimeout(reloadWhenQuiet, Math.max(wait, 500));
  }

  // ---- accounts -----------------------------------------------------------
  // The #accounts strip above the panes: a line for each account that isn't
  // simply working (docs/onboarding.md). data-accounts has every account at
  // load; SSE `account` replaces one as it changes. While an account's first
  // pull runs, the list refreshes every so often as mail lands (newest
  // first), and the account is read-only: the server refuses its writes.

  var acctEl = document.getElementById('accounts');
  // Keyed by account name, so with no prototype: constructor is a valid name.
  var accounts = Object.create(null);  // name -> the server's account view
  var acctOrder = [];
  var pullRefreshAt = 0;

  (function () {
    var list = null;
    try { list = JSON.parse((acctEl && acctEl.dataset.accounts) || 'null'); } catch (err) { /* no strip */ }
    (list || []).forEach(function (a) { accounts[a.name] = a; acctOrder.push(a.name); });
  })();

  function num(n) { return Number(n || 0).toLocaleString('en-US'); }

  // describePull words a first pull's progress as the server does
  // (web.DescribeProgress) and the bar widget does.
  function describePull(p) {
    var out;
    switch (p && p.phase) {
      case 'listing': out = 'listing messages: ' + num(p.done) + ' found'; break;
      case 'removing': out = 'removing deleted messages'; break;
      case 'content': out = 'downloading ' + num(p.done) + ' of ' + num(p.total); break;
      case 'metadata': out = 'checking labels ' + num(p.done) + ' of ' + num(p.total); break;
      default: return 'starting the download';
    }
    if (p.percent != null) out += ' (' + p.percent + '%)';
    if (p.frontier) {
      var d = new Date(p.frontier);
      if (!isNaN(d)) out += ', complete back to ' + d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
    }
    return out;
  }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  function acctButton(label, fn) {
    var b = el('button', null, label);
    b.type = 'button';
    b.addEventListener('click', fn);
    return b;
  }

  function acctPost(name, what) {
    return fetch('/accounts/' + encodeURIComponent(name) + '/' + what, {
      method: 'POST', credentials: 'same-origin', headers: writeHeaders({ Accept: 'application/json' }),
    }).then(function (res) {
      return res.json().catch(function () { return null; }).then(function (data) {
        if (!res.ok || !data || !data.ok) throw tagError(res, data);
        return data;
      });
    });
  }

  // reconnect runs the consent flow. The window opens on the click, before
  // the server answers with Google's URL, or a popup blocker would stop it;
  // the opener link is cut before it leaves for Google.
  function reconnect(name) {
    var w = window.open('', '_blank');
    if (w) { try { w.opener = null; } catch (err) { /* already cut */ } }
    acctPost(name, 'reauth').then(function (data) {
      if (data.connected) { // fixed meanwhile, e.g. `pneu account auth` in a terminal
        if (w) w.close();
        flash(name + ' is already connected to Gmail');
        return;
      }
      if (w) w.location = data.url; else window.open(data.url, '_blank', 'noopener');
      flash('Finish in the Google window; ' + name + ' reconnects when you allow access');
    }, function (err) {
      if (w) w.close();
      var help = lk && lk.reauthRefused(err) && lk.reauthHelp(name, linkInfo);
      if (help) { flash(help.lead + help.command + help.tail, 'error'); return; }
      fail('Reconnect ' + name, err);
    });
  }

  // word: an account name as a suggested command shows it (link.js).
  function word(n) { return Pneu.link ? Pneu.link.accountWord(n) : '<account>'; }

  function acctLine(a) {
    var p = el('p');
    p.dataset.account = a.name;
    p.appendChild(el('span', 'name', a.name));
    p.appendChild(document.createTextNode(': '));
    var text = function (t, cls) { p.appendChild(el('span', cls, t)); };
    switch (a.state) {
      case 'unconfigured':
        text('not set up. Run ');
        p.appendChild(el('code', null, 'pneu account add ' + word(a.name) + ' <address>'));
        break;
      case 'unauthorized':
        text('not connected to Gmail. Run ');
        p.appendChild(el('code', null, 'pneu account auth ' + word(a.name)));
        break;
      case 'needs-pull':
        if (a.failures > 0) {
          text('download stopped' + (a.error ? ' (' + a.error + ')' : '') + '; it retries by itself', 'bad');
          p.appendChild(acctButton('Retry now', function () {
            acctPost(a.name, 'pull').then(function (data) {
              // The phone's Retry may be held off (accounts.go): say when.
              if (phone && data && data.queued === false) flash(tri.spacedLine(data.wait));
            }).catch(function (err) { fail('Retry', err); });
          }));
        } else {
          text('waiting to download');
        }
        break;
      case 'pulling':
        var m = el('span', 'meter');
        if (a.progress && a.progress.percent != null) m.style.setProperty('--pct', a.progress.percent + '%');
        else m.classList.add('busy');
        p.appendChild(m);
        text(describePull(a.progress) + ' · read-only until it finishes');
        break;
      case 'reauth':
        if (a.authing && phone) {
          text('reconnecting at the server');
        } else if (a.authing) {
          text('waiting for you to allow access in the Google window');
          p.appendChild(acctButton('Cancel', function () {
            acctPost(a.name, 'reauth/cancel').catch(function (err) { fail('Cancel', err); });
          }));
        } else if (phone) {
          // Consent waits on the server's own port 8080: not from a phone.
          text('Gmail access expired or was revoked. Run ', 'bad');
          p.appendChild(el('code', null, 'pneu account auth ' + word(a.name)));
          text(' at the server.');
        } else if (lk && lk.reauthHelp(a.name, linkInfo)) {
          // A client: consent can't run from this page (409 reauth-on-server).
          var help = lk.reauthHelp(a.name, linkInfo);
          text(help.lead, 'bad');
          p.appendChild(el('code', null, help.command));
          text(help.tail);
        } else {
          text('Gmail access expired or was revoked', 'bad');
          p.appendChild(acctButton('Reconnect', function () { reconnect(a.name); }));
        }
        break;
      default:
        return null; // ready (or no engine): nothing to say
    }
    return p;
  }

  function renderAccounts() {
    if (!acctEl) return;
    var lines = acctOrder.map(function (n) { return acctLine(accounts[n]); }).filter(Boolean);
    acctEl.replaceChildren.apply(acctEl, lines);
  }

  // accountEvent takes an account's view, from SSE `account` or a hello;
  // first: from the document's first hello.
  function accountEvent(a, first) {
    if (!a || !a.name) return;
    var was = accounts[a.name];
    if (!was) acctOrder.push(a.name);
    accounts[a.name] = a;
    renderAccounts();
    lineNews(a);
    answerNews(a);
    // New mail lands newest first while a pull downloads: show it now and
    // then, never on the document's first hello (tri.pullRefresh).
    var d = tri.pullRefresh(a, !!first, Date.now(), pullRefreshAt);
    pullRefreshAt = d.last;
    if (d.refresh) reloadWhenQuiet();
  }

  renderAccounts();

  // The strip's height (--acc-h): narrow, the strip stays at the top and
  // the tube and the pager row stick below it (app.css). One observer for
  // the page, set at once and kept as the strip changes.
  (function () {
    var strip = document.getElementById('accounts');
    if (!strip) return;
    function measure() {
      document.documentElement.style.setProperty('--acc-h', strip.getBoundingClientRect().height + 'px');
    }
    measure();
    if (window.ResizeObserver) new ResizeObserver(measure).observe(strip);
  })();

  // ---- sync status ----------------------------------------------------------
  // How current the view is (SPEC "Sync state"), from each account's sync
  // state (data-accounts at load, SSE `account` after). In order: Checking…
  // while a sync R asked for is queued or running, or R has had no answer
  // yet (scheduled, launch and focus syncs are quiet); an account failing;
  // stale; how long ago the stalest account synced. Only ready accounts
  // count: one in its first pull or waiting on setup is the #accounts
  // strip's. Client mode adds link-down and update states here
  // (docs/client.md). The mark shows it (breathing while checking, hot on
  // a problem); the foot of the tube (#sync) says it only when it
  // matters: a problem, for as long as it lasts. What came of a sync S
  // asked for is a toast's (answer, below). A click
  // on either when hot, or ?, shows the details. With the tube folded the
  // foot is hidden and the mark's colour says it alone.

  // An account is failing at the bar's threshold (BarWidget.qml
  // accountSick): any failure.
  var SICK_FAILURES = 1;
  // A queued or running flag with no news this long lost its end event: a
  // reconnect's hello brings every account's view, so only a stream that
  // stays down gets here. A sync is bounded by gmi's own 10m timeout.
  var LINE_STUCK = 11 * 60 * 1000;
  // A request with no answer this long (the server never said queued)
  // stops showing Checking….
  var ASK_WAIT = 10000;
  var AGE_TICK = 30000;
  // How long the check and "Updated just now" stay after a sync, and the
  // fade that ends them (app.css #sync).
  // The states that are a problem: the mark turns hot, the foot says so
  // until it's over, and a click on the mark opens the details.
  var PROBLEM = { stale: true, error: true, link: true, worker: true };

  var lineEl = document.getElementById('sync');
  var lineText = lineEl && lineEl.querySelector('.text');
  var lineNudge = lineEl && lineEl.querySelector('.nudge');
  var markEl = document.getElementById('mark');
  var lineLive = document.getElementById('sync-live');
  var barLine = phone ? document.querySelector('#head > .line') : null;
  var syncEvery = (Number(lineEl && lineEl.dataset.every) || 120) * 1000;
  var busySince = Object.create(null); // account -> when it last said queued or running
  var askedAt = 0;    // an R the server hasn't answered with news
  var asked = Object.create(null);     // account -> 'sent' (R, no news yet) or 'busy' (R's sync seen queued or running)
  var askTimer = 0;
  var ageTimer = 0;
  var markHot = false; // a problem or a version nudge: the mark opens the details
  var lineSaid = null; // the last state announced (#sync-live)
  var syncInfo = null; // dialog#syncinfo, once opened
  var workers = null;  // service workers found on this origin: {removed, failed}

  // A service worker on pneu's origin (docs/client.md R4; docs/phone.md,
  // "The service worker"; docs/phone-local.md, "As built: 1b"). The
  // desk's AppCSP has worker-src 'none', so pneu never registers one
  // there, and finding one means something else did: every one is
  // unregistered. The phone's origin has two, WORKER_PAIRS, and notify.js
  // unregisters any registration that isn't exactly one of them in every
  // slot (a phone page without notify.js does the same here). Either way
  // the line says so: a worker that served this page could have served
  // this script too, so this is a tripwire after the reset, not the reset.
  // notify.js and shell.js carry the same line, and a Go test fails if
  // the three differ.
  var WORKER_PAIRS = [['/phone/push/worker.js', '/phone/push/'], ['/phone/app/worker.js', '/phone/app/']];
  var notify = phone ? Pneu.notify || null : null; // notify.js, the phone's page only
  function foundWorkers(w) {
    workers = w;
    renderLine();
  }
  // phoneWorker: r is exactly one of the phone's pairs, its scope and the
  // script of every populated slot.
  function phoneWorker(r) {
    var scripts = ['active', 'waiting', 'installing'].map(function (k) { return r[k]; }).filter(Boolean)
      .map(function (w) { return typeof w.scriptURL === 'string' ? w.scriptURL : ''; });
    return scripts.length > 0 && WORKER_PAIRS.some(function (p) {
      return r.scope === location.origin + p[1] && scripts.every(function (u) { return u === location.origin + p[0]; });
    });
  }
  if (notify) notify.start(foundWorkers);
  else if (navigator.serviceWorker && typeof navigator.serviceWorker.getRegistrations === 'function') {
    navigator.serviceWorker.getRegistrations().then(function (regs) {
      regs = (regs || []).filter(function (r) { return !phone || !phoneWorker(r); });
      if (!regs.length) return;
      if (lk) return lk.unregisterAll(regs).then(foundWorkers);
      regs.forEach(function (r) { r.unregister(); });
    }).catch(function () { /* no answer: nothing to say */ });
  }

  acctOrder.forEach(function (n) { if (accounts[n].queued || accounts[n].running) busySince[n] = Date.now(); });

  function readyAccounts() {
    return acctOrder.map(function (n) { return accounts[n]; }).filter(function (a) { return a && a.state === 'ready'; });
  }

  function busy(a) {
    return !!(a.queued || a.running) && Date.now() - (busySince[a.name] || 0) < LINE_STUCK;
  }

  // ago words an age as the line shows it.
  function ago(ms) { return tri.ago(ms, phone); }

  // syncOut: a sync R asked for is still out.
  function syncOut() {
    return !!askedAt || readyAccounts().some(function (a) { return asked[a.name] === 'busy' && busy(a); });
  }

  // lineState is the line's state: { state, text }, state one of worker (a
  // service worker was found: first, since nothing on the page can be
  // trusted then), link (a client's link down: nothing else on the line is
  // current then), checking, error, stale, fresh, or '' (nothing to say: no
  // ready account has synced).
  function lineState() {
    var worker = lk && lk.workerLine(workers, phone);
    if (worker) return worker;
    var down = lk && lk.lineState(linkInfo);
    if (down) return down;
    var accts = readyAccounts();
    if (syncOut()) return { state: 'checking', text: 'Checking…' };
    var sick = accts.filter(function (a) { return (a.failures || 0) >= SICK_FAILURES; });
    if (sick.length) return { state: 'error', text: sick[0].name + ': sync failing' + (sick.length > 1 ? ' +' + (sick.length - 1) : '') };
    // The view is only as fresh as its stalest account.
    var oldest = NaN;
    accts.forEach(function (a) {
      var t = a.lastSync ? Date.parse(a.lastSync) : NaN;
      if (!isNaN(t) && !(t >= oldest)) oldest = t;
    });
    if (isNaN(oldest)) return { state: '', text: '' };
    var age = Math.max(0, Date.now() - oldest);
    // Three missed periods, but never under six minutes: a short period
    // shouldn't call one slow sync stale.
    return { state: age > Math.max(3 * syncEvery, 360000) ? 'stale' : 'fresh', text: 'Updated ' + ago(age) };
  }

  function renderLine() {
    if (!lineEl) return;
    var st = lineState();
    lineEl.dataset.state = st.state;
    lineText.textContent = st.text;
    // The phone's line says nothing while fresh, as the desk's foot
    // doesn't: only checking and a problem are news there.
    if (barLine) {
      var barText = st.state === 'fresh' ? '' : st.text;
      barLine.dataset.state = st.state;
      barLine.textContent = barText;
      barLine.setAttribute('aria-label', (barText || 'Sync') + ' · details');
    }
    if (pulls) pulls.tend();
    // A client's version nudge, a muted tail (link.js; none on a server).
    var nudge = lk ? lk.nudge(linkInfo) : '';
    if (lineNudge) lineNudge.textContent = nudge;
    lineEl.classList.toggle('nudged', !!nudge);
    lineEl.classList.toggle('hot', !!PROBLEM[st.state]);
    lineEl.setAttribute('aria-label', (st.text || nudge || 'Sync') + (nudge && st.text ? ' · ' + nudge : '') + ' · details');
    markHot = !!PROBLEM[st.state] || !!nudge;
    if (markEl) {
      markEl.dataset.state = st.state;
      markEl.classList.toggle('hot', markHot);
      markEl.setAttribute('aria-label', 'pneu' + (st.text ? ' · ' + st.text : '') + (nudge ? ' · ' + nudge : '') + (markHot ? ' · sync details' : ''));
    }
    // The foot: a problem (or the nudge) stays; else it is empty.
    lineEl.hidden = !markHot;
    // The age ticks over only while it can matter: fresh turns stale.
    clearTimeout(ageTimer);
    ageTimer = st.state === 'fresh' || st.state === 'stale' ? setTimeout(renderLine, AGE_TICK) : 0;
    // Announce a change of state, not the age ticking over.
    var said = st.state + (st.state === 'error' || st.state === 'link' || st.state === 'worker' ? st.text : '');
    // A sync asked for is answered by its toast, which says it too.
    if (lineLive && lineSaid !== null && said !== lineSaid && !(answer && st.state !== 'checking')) lineLive.textContent = st.text;
    lineSaid = said;
    if (syncInfo && syncInfo.open) syncInfo.replaceChildren(syncDetails());
    var inHelp = help && help.open && help.querySelector('.syncinfo');
    if (inHelp) inHelp.replaceWith(syncDetails());
  }

  // lineAsk: R asked every account for a sync; Checking… until each one's
  // sync ends, or lineAsked gives up on the ones with no news.
  function lineAsk() {
    askedAt = Date.now();
    readyAccounts().forEach(function (a) { asked[a.name] = busy(a) ? 'busy' : 'sent'; });
    clearTimeout(askTimer);
    askTimer = setTimeout(lineAsked, ASK_WAIT);
    renderLine();
  }

  // lineAskedOnly ends R's Checking… for every account but those the
  // server queued (the phone's answer, which may hold some off).
  function lineAskedOnly(queued) {
    Object.keys(asked).forEach(function (n) { if (asked[n] === 'sent' && queued.indexOf(n) < 0) delete asked[n]; });
    if (!queued.length) { askedAt = 0; clearTimeout(askTimer); }
    renderLine();
  }

  function lineAsked() {
    askedAt = 0;
    clearTimeout(askTimer);
    Object.keys(asked).forEach(function (n) { if (asked[n] === 'sent') delete asked[n]; });
    renderLine();
    answerLost();
  }

  // lineNews takes an account's new view (SSE `account`) or a sync's start
  // or end. News of a queued or running sync answers R for that account;
  // its end after that ends R's Checking… there.
  function lineNews(a) {
    if (a.queued || a.running) {
      busySince[a.name] = Date.now();
      if (asked[a.name]) {
        asked[a.name] = 'busy';
        askedAt = 0;
      }
    } else if (asked[a.name] === 'busy') {
      delete asked[a.name];
    }
    renderLine();
  }

  // syncEvent applies `syncing` (running) or a sync's `sync` end to the
  // account's copy ahead of the `account` view that follows each.
  function syncEvent(name, running) {
    var a = name && accounts[name];
    if (!a) return;
    a.running = running;
    if (running) a.queued = false;
    lineNews(a);
  }

  // ---- what came of a sync that was asked for ------------------------------
  // answer is the sync S or a pull asked for, from the asking until a toast
  // says what came of it, or null: left, the accounts whose sync hasn't
  // ended; names, all it was asked of; heard, those whose `sync` was heard;
  // changed, one of them pulled something; url and rows, the list as it
  // was (newMail); over, every one has ended, and only the list is waited
  // for. On the desk a ring turns meanwhile; on the phone the pull's mark
  // is that. The server sends `sync`, then `view` if anything changed, then
  // `account`: an account has ended with its `account`, when the list is
  // already known to be behind.
  var ANSWER_KEY = 'pneu:sync-answer';
  var ANSWER_LONGEST = 60000, ANSWER_LIST = 15000;
  var answer = null, answerTimer = 0;

  function rowsNow() {
    return L.items.map(function (r) {
      return { key: rowId(r.dataset.account, r.dataset.thread), unread: r.classList.contains('unread'),
        ids: ((r.dataset.msgids || '') + ' ' + (r.dataset.threadIds || '')).split(' ').filter(Boolean) };
    });
  }

  // toasted is what the toast shows now: a standing Undo and a sweep are
  // never said over, and a failure only by what the hand asks for next.
  function toasted() {
    if (sweeping) return 'sweep';
    if (!statusEl || !statusEl.classList.contains('show')) return '';
    if (statusUndo) return 'undo';
    return statusKind === 'error' ? 'error' : statusMore && statusMore.bare ? 'ring' : 'words';
  }
  function answerRing() {
    var t = toasted();
    if (!phone && t !== 'undo' && t !== 'sweep') flash('', '', null, 0, { ico: 'pneu', busy: -1, bare: true });
  }

  function answerAsk() {
    var names = readyAccounts().map(function (a) { return a.name; });
    if (!names.length) return;
    // Asked again while the last is out: its list as it was then stands.
    if (!answer) answer = { left: [], names: [], heard: [], changed: false, url: L.root ? L.url : '', rows: L.root ? rowsNow() : [], over: false };
    answer.left = names;
    answer.names = names;
    answer.heard = [];
    answer.over = false;
    clearTimeout(answerTimer);
    answerTimer = setTimeout(answerDrop, ANSWER_LONGEST);
    answerRing();
  }

  function answerDrop() {
    clearTimeout(answerTimer);
    answer = null;
    if (toasted() === 'ring') hideFlash();
  }

  function answerHeard(d) {
    if (!answer || answer.left.indexOf(d.account) < 0) return;
    answer.heard.push(d.account);
    if (d.changed) answer.changed = true;
  }

  // answerNews: an account's view says its sync has ended. One whose
  // `sync` was missed (the stream was down) may have pulled anything.
  function answerNews(a) {
    if (!answer || answer.left.indexOf(a.name) < 0 || busy(a) || asked[a.name]) return;
    if (answer.heard.indexOf(a.name) < 0) answer.changed = true;
    answer.left = answer.left.filter(function (n) { return n !== a.name; });
    answerOver();
  }

  // answerLost lets go of the accounts with no sync to wait for: held off
  // by the server, or never heard from. With nothing else, nothing is said.
  function answerLost() {
    if (!answer || answer.over) return;
    answer.names = answer.names.filter(function (n) { return answer.left.indexOf(n) < 0 || asked[n] || answer.heard.indexOf(n) >= 0; });
    answer.left = answer.left.filter(function (n) { return answer.names.indexOf(n) >= 0; });
    if (!answer.names.length) answerDrop();
    else answerOver();
  }

  function answerOver() {
    if (!answer || answer.left.length || answer.over) return;
    answer.over = true;
    clearTimeout(answerTimer);
    answerTimer = setTimeout(function () { answerTend(true); }, ANSWER_LIST);
    answerTend();
  }

  // answerTend says it, once the list is as the sync left it (now: as it
  // stands).
  function answerTend(now) {
    if (!answer || !answer.over) return;
    var sick = answer.names.filter(function (n) { return accounts[n] && (accounts[n].failures || 0) >= SICK_FAILURES; });
    if (!now && !sick.length && answer.changed && L.root && tri.behind(L.label, L.need)) return;
    var same = L.root && L.url === answer.url;
    var w = tri.syncWords({ sick: sick, changed: answer.changed,
      fresh: answer.changed && same ? tri.newMail(answer.rows, rowsNow(), !!L.root.querySelector(':scope > .pager a[rel=next]')) : 0 });
    var t = toasted();
    clearTimeout(answerTimer);
    answer = null;
    if (t !== 'undo' && t !== 'sweep' && t !== 'error') flash(w.text, w.kind, null, 0, w.kind ? null : { ico: 'tick' });
  }

  // A list on its own page shows what came by loading again: the answer
  // goes with it, for the page that loads to give.
  function answerStash() {
    if (!answer) return;
    var json = JSON.stringify({ at: Date.now(), answer: answer });
    storage(function (s) { s.setItem(ANSWER_KEY, json); });
  }
  function answerUnstash() {
    var v = storage(function (s) { var x = s.getItem(ANSWER_KEY); s.removeItem(ANSWER_KEY); return x; });
    try { v = JSON.parse(v); } catch (e) { return; }
    if (answer || !v || !v.answer || !Array.isArray(v.answer.rows) || !(Date.now() - v.at < ANSWER_LIST)) return;
    answer = v.answer;
    answerTimer = setTimeout(answer.over ? function () { answerTend(true); } : answerDrop, answer.over ? ANSWER_LIST : ANSWER_LONGEST);
    if (answer.over) ready.then(function () { answerTend(); });
    else answerRing();
  }

  function clock(t) {
    var d = new Date(t);
    var today = new Date().toDateString() === d.toDateString();
    return (today ? '' : d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' }) + ' ') +
      d.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' });
  }

  // syncDetails is the details: each account's last sync, what it's doing,
  // and its failures, for dialog#syncinfo and the top of the ? overlay.
  function syncDetails() {
    var pu = Pneu.push || null;
    var polls = pu ? pu.poll(acctOrder.map(function (n) { return accounts[n]; }), syncEvery / 1000)
      : { foot: 'Checks every ' + Math.round(syncEvery / 1000) + 's', per: Object.create(null) };
    var box = el('div', 'syncinfo');
    box.appendChild(el('h2', null, 'Sync'));
    var dl = el('dl');
    acctOrder.forEach(function (n) {
      var a = accounts[n];
      var dd = el('dd');
      var t = a.lastSync ? Date.parse(a.lastSync) : NaN;
      dd.appendChild(document.createTextNode(isNaN(t) ? 'never synced' : 'synced ' + clock(t) + ' '));
      if (!isNaN(t)) dd.appendChild(el('span', 'when', '(' + ago(Date.now() - t) + ')'));
      var doing = a.state !== 'ready' ? ({ pulling: 'first download', 'needs-pull': 'waiting to download', reauth: 'needs reconnecting',
        unconfigured: 'not set up', unauthorized: 'not connected' })[a.state] || a.state
        : busy(a) ? (a.running ? 'checking now' : 'check queued') : '';
      if (doing) dd.appendChild(document.createTextNode(' · ' + doing));
      if (polls.per[n]) dd.appendChild(document.createTextNode(' · ' + polls.per[n]));
      if (a.failures > 0 || a.error) {
        dd.appendChild(el('br'));
        dd.appendChild(el('span', 'bad', (a.failures > 0 ? a.failures + ' failed sync' + (a.failures === 1 ? '' : 's') : 'error') +
          (a.error ? ': ' + a.error : '')));
      }
      // Instant mail (docs/push.md D7): never red, never on the line.
      if (pu) {
        var o = { word: word(n), server: lk ? lk.remoteName(linkInfo) : null, now: Date.now(), ago: ago };
        var inst = pu.line(a.push, o);
        dd.appendChild(el('br'));
        dd.appendChild(document.createTextNode(inst.text));
        if (inst.fix) {
          dd.appendChild(document.createTextNode('. ' + inst.fix.lead));
          dd.appendChild(el('code', null, inst.fix.command));
          dd.appendChild(document.createTextNode(inst.fix.tail));
        }
        // Contacts (docs/contacts.md C9): no line while it's off.
        var c = pu.contacts(a.contacts, o);
        if (c) {
          dd.appendChild(el('br'));
          dd.appendChild(document.createTextNode(c.text));
          if (c.fix) {
            dd.appendChild(document.createTextNode('. ' + c.fix.lead));
            dd.appendChild(el('code', null, c.fix.command));
            dd.appendChild(document.createTextNode(c.fix.tail));
          }
        }
        dd.appendChild(el('br'));
        dd.appendChild(document.createTextNode(pu.attention(a.attention)));
      }
      dl.appendChild(el('dt', null, n));
      dl.appendChild(dd);
    });
    if (!acctOrder.length) dl.appendChild(el('dd', null, 'no accounts'));
    box.appendChild(dl);
    // A client's link: its state and both builds (none on a server).
    var rows = lk ? lk.details(linkInfo) : [];
    if (rows.length) {
      box.appendChild(el('h2', null, 'Link'));
      var ldl = el('dl');
      rows.forEach(function (row) {
        ldl.appendChild(el('dt', null, row[0]));
        ldl.appendChild(el('dd', null, row[1]));
      });
      box.appendChild(ldl);
    }
    var foot = el('p', 'foot', polls.foot + ' · ');
    foot.appendChild(el('kbd', null, 'S'));
    foot.appendChild(document.createTextNode(' checks now'));
    box.appendChild(foot);
    return box;
  }

  function showSyncInfo() {
    if (!syncInfo) {
      syncInfo = document.createElement('dialog');
      syncInfo.id = 'syncinfo';
      syncInfo.addEventListener('click', function () { syncInfo.close(); });
      document.body.appendChild(syncInfo);
    }
    syncInfo.replaceChildren(syncDetails());
    syncInfo.showModal();
  }

  if (lineEl) lineEl.addEventListener('click', showSyncInfo);
  if (barLine) barLine.addEventListener('click', showSyncInfo);
  // The mark: the details when sync is in trouble, else the easter egg.
  if (markEl) markEl.addEventListener('click', function () { if (markHot) showSyncInfo(); else playEgg(); });
  renderLine();

  // The phone's stream (resume.js): reopened on every return, the page
  // reconciled from its hello before anything else.
  var resume = phone && Pneu.resume && window.EventSource ? Pneu.resume.create({
    open: function (helloed) {
      var es = new EventSource('/events');
      events = es;
      wireEvents(es, helloed);
      return es;
    },
    close: function (es) {
      es.close();
      if (events === es) events = null;
    },
    hello: function (h) {
      onHello(h);
      settleDrafts();
    },
    back: phoneBack,
  }, document.hidden) : null;

  // settleDrafts settles every draft whose send this phone lost sight of
  // (compose.js, docs/phone-compose.md section 4), at each hello of the
  // page's stream: the load's, a return's, a reconnect's. A list or a
  // thread says each answer in a toast that opens the draft.
  function settleDrafts() {
    if (!Pneu.compose || !Pneu.compose.settleAll) return;
    Pneu.compose.settleAll({
      toast: L.root || T.root ? function (text, kind, action) { flash(text, kind, action); } : null,
    });
  }

  function openEvents() {
    if (events || !window.EventSource) return;
    if (resume) { resume.start(); return; }
    // Reconnects are the browser's; each new stream opens with hello.
    events = new EventSource('/events');
    wireEvents(events, onHello);
  }

  // wireEvents listens on stream es; hello(h) takes each of its hellos.
  function wireEvents(es, hello) {
    es.addEventListener('hello', whenReady(function (e) {
      var h = null;
      try { h = JSON.parse(e.data); } catch (err) { return; }
      if (h) hello(h);
    }));
    es.addEventListener('view', whenReady(function (e) {
      var ev = null;
      try { ev = JSON.parse(e.data); } catch (err) { return; }
      if (ev && typeof ev.epoch === 'string' && typeof ev.gen === 'number') onView(ev);
    }));
    es.addEventListener('syncing', function (e) {
      var d = null;
      try { d = JSON.parse(e.data); } catch (err) { return; }
      syncEvent(d.account, true);
    });
    // A sync's end, for the status line; one that pulled something is
    // also a `view`, which refreshes.
    es.addEventListener('sync', function (e) {
      var d = null;
      try { d = JSON.parse(e.data); } catch (err) { return; }
      if (!d || d.op === 'push') return;
      answerHeard(d);
      syncEvent(d.account, false);
    });
    // The status: the Later station shows every thread it holds.
    es.addEventListener('status', function (e) {
      var d = null;
      try { d = JSON.parse(e.data); } catch (err) { return; }
      setLater(d);
    });
    // The desk's theme; the phone keeps its own light and dark.
    if (!phone) es.addEventListener('theme', reloadTheme);
    // A client daemon's own: its link to the server changed.
    es.addEventListener('link', function (e) {
      try { setLink(JSON.parse(e.data)); } catch (err) { /* ignore */ }
    });
    es.addEventListener('account', function (e) {
      try { accountEvent(JSON.parse(e.data), false); } catch (err) { /* ignore */ }
    });
    es.addEventListener('auth', function (e) {
      var d = null;
      try { d = JSON.parse(e.data); } catch (err) { return; }
      if (d.ok) flash(d.account + ' reconnected to Gmail');
      else flash('Reconnecting ' + d.account + ' failed: ' + (d.error || 'cancelled'), 'error');
    });
  }

  // A field with the focus lets it go as the page goes into the
  // back-forward cache, and has it again on the way back. Chromium evicts a
  // cached page whose widget reports a text field once it is in
  // (IgnoreEventAndEvict; DisallowActivationReason 53,
  // kTextInputStateChanged), and the page still draws a frame if one was
  // asked for before it learns it is hidden: the frame pageswap's
  // skipTransition (tube.js) asks for, or any animation's. A focused field
  // reports itself at that frame, and back then loads the page anew, its
  // undo gone. Unfocused, it reports nothing. The desk's alone: WebKit has
  // no such rule, and iOS raises no keyboard for a focus() without a tap.
  var heldFocus = null;
  if (!phone) {
    window.addEventListener('pagehide', function (e) {
      var a = document.activeElement;
      if (!e.persisted || !a || !(a.isContentEditable || /^(INPUT|TEXTAREA)$/.test(a.tagName))) return;
      heldFocus = a;
      a.blur();
    });
    window.addEventListener('pageshow', function (e) {
      var a = heldFocus;
      heldFocus = null;
      if (e.persisted && a && a.isConnected && (!document.activeElement || document.activeElement === body)) a.focus({ preventScroll: true });
    });
  }

  // A list restored from the back-forward cache after a triage elsewhere
  // (archive on the thread page, read-on-open) is stale: reload it.
  var genAtHide = null;
  window.addEventListener('pagehide', function () { genAtHide = gen(); });
  window.addEventListener('pageshow', function (e) {
    // Back to a page that left by a search: its field, marked sent, would
    // otherwise stay open (and hold off the list's reloads) for good.
    if (e.persisted) closeSearchField();
    // The phone's stream is gone too: the hello of the one resume.js
    // opens decides what is stale, not this window's stored generation.
    if (e.persisted && !resume && gen() !== genAtHide) {
      if (split && L.root) refreshList();
      else if (primary === 'list') { location.reload(); return; }
    }
    flashStored();
  });

  // ---- the phone's touch controls (touch.js; docs/phone.md "As built:
  // step 3c") ---------------------------------------------------------------
  // A row held opens its sheet, and one swiped left is archived; the
  // floating controls open the views, search and the card; a pull asks for
  // a sync; a thread has its strip and its way back. Every write
  // goes through the same functions the keys call, so the phone sends
  // exactly what its keys would: the ids the page rendered, one action one
  // request, nothing past the cap.

  // PHONE_UNDO_MS: how long the phone's undo toast stays, to be reached.
  var PHONE_UNDO_MS = 10000;
  var DESK_UNDO_MS = 8000;

  function subjectOf(el) {
    var s = el && el.querySelector('.subject');
    return s ? s.textContent : '';
  }

  // rowSheet opens row's actions. What it acts on is taken now, from the
  // row as held: its account and the ids it was rendered with. The list
  // isn't drawn again while the sheet is up (touchHolds), so the row is
  // still the list's when a pick runs; if it has gone all the same (an
  // undo put the list back), the pick does nothing and says so.
  function rowSheet(row) {
    if (!L.root || L.items.indexOf(row) < 0 || sweepHolds()) return;
    select(L, L.items.indexOf(row), false);
    var held = heldRow(row);
    touch.sheet({
      label: 'Actions',
      title: subjectOf(row),
      items: touch.rowActions({
        flagged: row.classList.contains('flagged'), unread: row.classList.contains('unread'), attn: row.dataset.attn || '',
      }, L.root.dataset.view),
      pick: whenReady(function (act) { rowAct(act, held); }),
      closed: touchReleased,
    });
  }

  function heldRow(row) {
    return { el: row, data: { account: row.dataset.account, threadIds: row.dataset.threadIds, msgids: row.dataset.msgids } };
  }

  // startSwipe is the list's gestures (touch.js swiping): a row held opens
  // its sheet, and one swiped left is that sheet's Archive, or its Trash
  // where the row's mail usually gets that (touch.swipeAct of the server's
  // data-usual, which only Inbox's, Later's and Noise's rows carry), on a
  // list whose sheets offer Archive; one swiped right goes one step out
  // (touch.swipeRight: Later, Noise, and on Noise its Spam), whatever its
  // star or its word. Each is by rowAct
  // with what the row held as the finger took it. A list the act takes no
  // row from (All) has it back where it was. None begins beside a thread, during a sweep, under a dialog or on a page
  // pulled down. #panes outlives every list drawn in it.
  function startSwipe() {
    var s = touch.swiping(panes, 'main.list li.row', rowSheet, {
      standing: function (li) {
        if (split || maxed || sweeping || document.hidden || !L.root || L.items.indexOf(li) < 0) return null;
        if (pulls && pulls.pulled() || document.querySelector('dialog[open]')) return null;
        return touch.rowActions({}, L.root.dataset.view).some(function (a) { return a.id === 'archive'; }) ? heldRow(li) : null;
      },
      act: function (held, li) {
        if (stirring[rowId(li.dataset.account, li.dataset.thread)]) return 'archive';
        return touch.swipeAct(li.dataset.usual, li.classList.contains('flagged'), L.root.dataset.view);
      },
      right: function (held, li) { return touch.swipeRight(L.root.dataset.view, li.dataset.attn); },
      take: function (held, li, act) {
        rowAct(act, held);
        // A refresh the finger held off is due, once the swipe has let go.
        setTimeout(touchReleased, 0);
        return L.items.indexOf(li) < 0;
      },
      ended: function () { touchReleased(true); },
    });
    function leave() { s.away(); s.cancel(); }
    document.addEventListener('visibilitychange', function () { if (document.hidden) leave(); });
    window.addEventListener('pagehide', leave);
    return s;
  }
  var swipes = touch && panes ? startSwipe() : null;

  function rowAct(act, held) {
    var row = held.el, i = L.items.indexOf(row);
    if (i < 0 || row.dataset.account !== held.data.account) { flash('The list changed: nothing done'); return; }
    select(L, i, false);
    if (act === 'attention') attnChoose(null, 'list');
    else if (act === 'later' || act === 'noise') attnMove(row, held.data, touch.MOVES[act]);
    else if (act === 'star' || act === 'unstar' || act === 'unread' || act === 'read') listToggle(function () { return act; }, act === 'unread', held.data);
    else listRemove(act, tri.tagArgs(act, held.data, 'row', phone));
  }

  // attnMove is a swipe right's write: the chooser's "just this thread" at
  // level, on the ids the finger took, never a rule about its sender.
  function attnMove(row, data, level) {
    if (Pneu.attn.splitIds(data.msgids).length > Pneu.attn.MAX_IDS) { flash(tri.TOO_MANY, 'error'); return; }
    attnSet({ kind: 'list', el: row, account: data.account, thread: row.dataset.thread, ids: data.msgids, level: row.dataset.attn, by: row.dataset.attnBy }, level);
  }

  // replySync draws the strip's Reply for the selected message: as it
  // moves, and with the rest of the strip.
  function replySync() {
    var b = stripEl && T.root && stripEl.querySelector('button[data-act=reply]');
    if (!b) return;
    var verb = replyVerb();
    b.hidden = !verb;
    if (!verb) return;
    touch.setIcon(b, touch.ICONS[verb]);
    b.setAttribute('aria-label', touch.VERBS[verb]);
  }

  var barEl = touch ? document.getElementById('bar') : null;
  var stripEl = touch ? document.getElementById('strip') : null;

  // stripSync draws the strip for the thread as it is (docs/phone-native.md
  // "The strip, for the thumb"): its four in their one order, only what
  // the phone may send from the list it was opened from, and the mark on
  // whichever of Archive and Trash this mail usually gets (touch.usual of
  // the server's data-usual; a starred thread's is Archive).
  function stripSync() {
    if (!stripEl || !T.root) return;
    var root = T.root, inView = root.dataset.in || '';
    var flagged = threadState(T.items).flagged;
    var u = touch.usual(root.dataset.usual, flagged);
    replySync();
    Array.prototype.forEach.call(stripEl.querySelectorAll('button[data-act]'), function (b) {
      var act = b.dataset.act;
      if (act === 'reply') return;
      if (act === 'archive') b.hidden = inView === 'trash' || inView === 'spam';
      else if (act === 'trash') b.hidden = !!tri && !!tri.skip('trash', inView, true);
      else if (act === 'more') b.hidden = !!tri && !touch.threadMore(inView, { flagged: flagged, reply: replyVerb() }).length;
      b.toggleAttribute('data-usual', (act === 'archive' || act === 'trash') && act === u && !b.hidden);
      touch.setIcon(b, touch.ICONS[act]);
    });
  }

  if (stripEl) stripEl.addEventListener('click', function (e) {
    var b = e.target.closest('button[data-act]');
    if (!b || !T.root) return;
    var act = b.dataset.act;
    if (act === 'archive' || act === 'trash') whenReady(function () { threadRemove(act); })();
    else if (act === 'reply') { if (replyVerb()) answer(replyVerb())(); }
    else if (act === 'more') whenReady(moreSheet)();
  });

  // moreSheet is the thread's More sheet: Reply, where the strip's is Reply
  // All, and Forward, for the message selected as it opens; then Star or
  // Unstar, Mark unread, Spam and Attention…, read off the page then too.
  // A star does what its item said, on the messages the page showed then
  // (threadStar's snap), whatever a refetch draws before the pick.
  function moreSheet() {
    var root = T.root;
    if (!root) return;
    var flagged = threadState(T.items).flagged;
    var level = Pneu.attn ? Pneu.attn.level(root.dataset.attn) : null;
    var msg = cur(T);
    var snap = { verb: flagged ? 'unstar' : 'star', root: root, arts: T.items, msgids: root.dataset.msgids };
    touch.sheet({
      label: 'More actions',
      title: subjectOf(root.querySelector(':scope > h1')),
      items: touch.threadMore(root.dataset.in || '', { flagged: flagged, attn: level || '', reply: replyVerb() }),
      closed: touchReleased,
      pick: function (pick) {
        if (pick === 'reply' || pick === 'forward') openCompose(answerURL(msg, pick));
        else if (pick === 'star' || pick === 'unstar') whenReady(function () { threadStar(snap); })();
        else if (pick === 'unread') whenReady(threadUnread)();
        else if (pick === 'spam') threadRemove('spam');
        else if (pick === 'attention') whenReady(function () { attnChoose(null, 'thread'); })();
      },
    });
  }

  // A list's compose button (docs/phone-compose.md, section 9): what c
  // does, the card rising from the list.
  var toCompose = touch ? document.getElementById('to-compose') : null;
  if (toCompose) toCompose.addEventListener('click', compose);

  // The controls' sheets: the views (stations, by touch) and search. A tap on
  // the backdrop closes either; touch.armed holds off the finger that
  // opened it.
  var viewsEl = touch ? document.getElementById('views') : null;
  var findEl = touch ? document.getElementById('find') : null;
  var notifyEl = touch && notify ? document.getElementById('notify') : null;
  [viewsEl, findEl].forEach(function (d) {
    if (!d) return;
    touch.armed(d, function (e) {
      if (e.target.closest('button.cancel')) { d.close(); touchReleased(); }
      else if (d === viewsEl && notifyEl && e.target.closest('button.notify-open')) { d.close(); notify.returned(); notifyEl.showModal(); }
    });
    d.addEventListener('close', touchReleased); // Esc, the backdrop, a station
  });

  // The notifications sheet (notify.js): the state in words, what to run
  // at the server, and one button, whose tap is the one iOS lets ask for
  // the permission. The views item names the state too.
  function drawNotify() {
    var v = notify.current();
    var nstate = viewsEl && viewsEl.querySelector('.notify-open .nstate');
    if (nstate) nstate.textContent = v.short;
    if (!notifyEl) return;
    notifyEl.querySelector('.ntext').textContent = v.text;
    var cmd = notifyEl.querySelector('.ncmd');
    cmd.hidden = !v.cmd;
    cmd.querySelector('code').textContent = v.cmd;
    var b = notifyEl.querySelector('.nact');
    b.hidden = !v.act;
    b.dataset.act = v.act;
    b.textContent = v.label;
  }
  if (notifyEl) {
    notify.listen(drawNotify);
    drawNotify();
    touch.armed(notifyEl, function (e) {
      if (e.target.closest('button.cancel')) { notifyEl.close(); return; }
      var b = e.target.closest('button.nact');
      if (b && b.dataset.act) notify.run(b.dataset.act);
    });
    notifyEl.addEventListener('close', touchReleased);
  }

  // An undo toast whose time ran out while the page slept (timers stop in
  // the background and in the back-forward cache) goes as it wakes.
  function expireToast() {
    if (statusUndo && Date.now() >= statusUndo.until) hideFlash();
  }
  if (touch) {
    window.addEventListener('pageshow', expireToast);
    document.addEventListener('visibilitychange', function () { if (!document.hidden) expireToast(); });
  }

  function openFind() {
    if (!findEl || findEl.open) return !!findEl;
    findEl.showModal();
    var input = findEl.querySelector('input');
    input.focus();
    input.select();
    return true;
  }

  var homeEl = viewsEl && viewsEl.querySelector('a[href="/"]');
  if (homeEl) homeEl.href = homeURL();
  var toHome = touch ? document.getElementById('to-home') : null;
  if (toHome) toHome.href = homeURL();

  // The views sheet, from the capsule's button (base.html phone-piles),
  // with the view it is on in focus.
  function openViews() {
    if (!viewsEl || viewsEl.open) return;
    viewsEl.showModal();
    var here = viewsEl.querySelector('[aria-current]');
    if (here) here.focus({ preventScroll: true });
  }
  var toViews = touch ? document.getElementById('to-views') : null;
  if (toViews) toViews.addEventListener('click', openViews);
  var toFind = touch ? document.getElementById('to-find') : null;
  if (toFind) toFind.addEventListener('click', openFind);

  if (findEl) findEl.querySelector('form').addEventListener('submit', function (e) {
    var q = findEl.querySelector('input').value;
    if (!q.trim()) { e.preventDefault(); findEl.close(); return; }
    noteView('/search?' + new URLSearchParams([['q', q]]).toString());
  });

  // A list's tap on another list (the capsule's half, a view in the sheet,
  // a search) leaves that list its note (touch.js viewNote), and the page
  // it names fades in where this one was. Only a list leaves one, and
  // never for the view it is on: a thread's way to a view cuts, as before.
  function noteView(to) {
    var note = L.root ? touch.viewNote(to, Date.now()) : '';
    if (note) storage(function (s) { s.setItem(FROM_KEY, note); });
  }
  if (touch) document.addEventListener('click', function (e) {
    var a = e.defaultPrevented || !e.target.closest ? null : e.target.closest('#piles a[href], #views a.station[href]');
    if (a && !a.hasAttribute('aria-current')) noteView(a.getAttribute('href'));
  });

  // startPull is a list's pull (touch.js pulling), the phone's one way to
  // sync by touch: what R does, asked by the hand. It moves one mark, the
  // navigation row's, or an empty list's own ink, as the local inbox's
  // does (phone-sheets.css data-pull and data-mark): drawn by the pull,
  // it retraces while the sync is out (tide), ends whole and fades
  // (ending). holds: the list can't be drawn again now, for PULL_HOLD at
  // the most once a pull has crossed, so a slow sync hides no mail.
  var PULL_HOLD = 10000, PULL_LONGEST = 60000;
  function startPull() {
    var root = document.documentElement, rowMark = document.querySelector('#nav-mark .mark');
    if (!rowMark) return null;
    var tide = null, ending = null, timer = 0, heldTill = 0;
    // An empty list's ink: the page has it with rows too, not shown.
    function ink() { return L.root && !L.items.length ? touch.traced(L.root.querySelector('#ink')) : null; }
    function mark(name, value) {
      if (value === null) root.removeAttribute(name);
      else root.setAttribute(name, value);
    }
    function say() {
      mark('data-mark', tide ? (tide.big ? 'big' : 'loop') : ending);
      mark('data-pull', pull.popped() ? '' : null);
    }
    function tend() {
      if (!tide) return;
      clearTimeout(timer);
      var now = Date.now();
      if (!tide.end) {
        if (syncOut() && now < tide.till) { timer = setTimeout(tend, tide.till - now); return; }
        tide.end = still() ? now : touch.whole(tide.at, now);
      }
      if (now < tide.end) { timer = setTimeout(tend, tide.end - now); return; }
      ending = !tide.big ? 'fade' : ink() ? 'done' : null;
      tide = null;
      say();
      timer = setTimeout(rest, touch.ENDING_MS);
    }
    function rest() {
      clearTimeout(timer);
      tide = ending = null;
      say();
      touchReleased(true);
    }
    var pull = touch.pulling({
      mark: function () { return ink() || rowMark; },
      may: function (crossed) {
        return primary === 'list' && !split && !maxed && !document.hidden && !sweeping && !(swipes && swipes.on()) &&
          (crossed || (!tide && !syncOut())) && !document.querySelector('dialog[open]');
      },
      sync: function () {
        var now = Date.now();
        clearTimeout(timer);
        tide = { at: now, till: now + PULL_LONGEST, big: !!ink(), end: 0 };
        ending = null;
        heldTill = now + PULL_HOLD;
        setTimeout(function () { touchReleased(true); }, PULL_HOLD);
        say();
        syncNow();
      },
      unfade: function () {
        if (!ending) return false;
        clearTimeout(timer);
        ending = null;
        return true;
      },
      popped: say,
      ended: function () { touchReleased(true); },
    });
    function leave() { pull.end(); if (tide || ending) rest(); }
    document.addEventListener('visibilitychange', function () { if (document.hidden) leave(); });
    window.addEventListener('pagehide', leave);
    function titled() {
      root.toggleAttribute('data-scrolled', touch.pastTitle(window.scrollY, root.scrollHeight, window.innerHeight));
    }
    window.addEventListener('scroll', titled, { passive: true });
    titled();
    return {
      pulled: function () { return pull.far() > 0; },
      holds: function () { return pull.far() > 0 || (!!(tide || ending) && Date.now() < heldTill); },
      tend: tend,
    };
  }
  var pulls = touch ? startPull() : null;

  // startDial makes the empty mark of Inbox, Later and Noise the way
  // between them (touch.js dialing), where the sheet has Later (attention
  // is on): the way a tap on the view goes.
  function startDial() {
    var dial = touch.dialing({
      at: function () {
        if (split || maxed || document.hidden || !L.root || L.items.length || document.querySelector('dialog[open]')) return -1;
        return touch.dialOf(L.root.dataset.view);
      },
      go: function (view) {
        var to = view === 'inbox' ? homeURL() : '/' + view;
        noteView(to);
        location.assign(to);
      },
    });
    document.addEventListener('visibilitychange', function () { if (document.hidden) dial.cancel(); });
    window.addEventListener('pagehide', dial.cancel);
  }
  if (touch && document.querySelector('#views a[href="/later"]')) startDial();

  // Back: to the list this thread was opened from, as it was left (the
  // history entry before this one, so its scroll comes back), else a link
  // to the last list viewed. Only this history entry says the list opened
  // it (history.state.fromList, which claimOpened writes once, as the
  // page loads, from what the list's tap left in the tab a moment
  // before): a stored path alone would vouch for a later visit to the
  // same thread whose entry before it is the pairing page, or nothing.
  // Every list URL a link is made of passes tri.listURL, or where it is
  // only a way back tri.fromURL.
  // The tap's note names the threads under the tapped one too (next): the
  // entry keeps them, checked, beside fromList, so a reload keeps both.
  // Only a page at a thread path as the server makes one claims a note.
  function claimOpened() {
    var st = history.state;
    if (st && typeof st.fromList === 'string') return;
    var v = null;
    try { v = JSON.parse(storage(function (s) { return s.getItem(FROM_KEY); })); } catch (e) { /* none */ }
    storage(function (s) { s.removeItem(FROM_KEY); });
    var age = v && typeof v.at === 'number' ? Date.now() - v.at : -1;
    if (!v || !tri.threadPath(location.pathname) || v.thread !== location.pathname || !(age >= 0 && age < tri.FROM_MS)) return;
    if (!tri.fromURL(v.list)) return;
    history.replaceState(Object.assign({}, st, { fromList: v.list, next: tri.nextPaths(v.next) }), '');
  }

  // openedFrom is the list this entry was opened from, or null.
  function openedFrom() {
    var st = history.state;
    if (!st || typeof st.fromList !== 'string') return null;
    return tri.fromURL(st.fromList);
  }

  var backEl = barEl && barEl.querySelector('a.back');
  if (backEl) {
    claimOpened();
    backEl.href = openedFrom() || storedView();
    backEl.addEventListener('click', function (e) {
      if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
      if (openedFrom() && history.length > 1) {
        e.preventDefault();
        history.back();
      }
    });
  }

  // A thread a list opened says so as it hides, for that list's page to
  // slide back in (touch.js revealType's pop); one with no list says
  // nothing.
  if (touch && T.root) {
    window.addEventListener('pagehide', function () {
      leftSlow();
      var list = openedFrom();
      if (list) storage(function (s) { s.setItem(touch.POP_KEY, JSON.stringify({ at: Date.now(), list: list })); });
    });
  }

  setPrimary(primary); // also shows the footer's keys
  if (primary === 'list') storage(function (s) { s.setItem(VIEW_KEY, L.url); });
  if (L.root) {
    L.label = pageLabel(document);
    initList(L.root);
    // Reloaded for new mail (narrow; reloadWhenQuiet): it opens in.
    var stashed = mo && mo.unstash(L.url);
    if (stashed && moving()) mo.arrive(L.items, mo.freshRows(stashed, L.shown.keys), L.sel, L.cursor);
    answerUnstash();
  }
  if (T.root) {
    if (tube) tube.placeThread(); // as pagereveal did, where it didn't run
    T.label = pageLabel(document);
    T.url = location.pathname;
    initThread(T.root);
    readOnOpen();
    stripSync();
  }
  if (B && tube) tube.placeThread();
  ready.then(initSplit);
  // Restored from the back-forward cache, the panes are as they were left,
  // but for a draft that went down as its page did.
  window.addEventListener('pageshow', function (e) {
    if (!e.persisted) return;
    if (B) raiseNow();
  });
  if (resume) {
    window.addEventListener('pagehide', function () { resume.pagehide(); });
    window.addEventListener('pageshow', function (e) { resume.pageshow(e.persisted); });
    document.addEventListener('visibilitychange', function () { resume.visibility(document.hidden); });
  }
  openEvents(); // every page: sync refreshes lists, theme restyles any page
})();
