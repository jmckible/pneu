// The local inbox's actions (docs/phone-local.md, "Step 3: the
// contract"): a held row's sheet, a row's swipe and the attention
// chooser, the writes they send, the pull that syncs, the toast with its
// Undo, the floating controls with their two sheets, and the server's
// event stream. It draws no row and reads no copy: shell.js hands it, at an admitted
// launch's show, what is drawn and whether it may act (page), and takes
// back what holds a redraw (start). Nothing here runs before that, and
// once shell.js retires every answer, timer and event is dropped.
//
// The sheet, the chooser, the words and the stream's rules are the online
// pages' own files: touch.js, attn.js, dialog.js, triage.js, resume.js.
// Mail reaches the page only as text (TestShellTextOnly). sessionStorage
// holds only the keys the online pages share, and nothing of mail's words
// goes into them from here.
var pneuAct = (function () {
  'use strict';

  // The keys, as app.js names them: the undo stack, a toast in hand, and
  // when the server last queued a sync this tab asked for.
  var UNDO_KEY = 'pneu:undo';
  var FLASH_KEY = 'pneu:flash';
  var SYNC_KEY = 'pneu:phone-sync';

  // One action, its retry and their bodies included, ends within this.
  var WRITE_MS = 40000;
  // How long a toast stays: with an Undo, an error, anything else; and a
  // plain one handed over by another page counts from when it was shown.
  var UNDO_MS = 10000, ERROR_MS = 6000, SAID_MS = 4000;
  // A run of view events is one check-in, once this has passed without
  // another, and at most this after the first.
  var VIEW_MS = 500, VIEW_MOST_MS = 3000;
  // The launch's and the returns' quiet sync, spaced across the app's
  // pages (app.js RETURN_SYNC_GAP).
  var SYNC_GAP = 20000;
  // How long a Sync asked for is said to be checking with no word of its
  // end.
  var SYNC_MS = 60000;
  // How long a swiped row takes to go back, shell.css's transition.
  var BACK_MS = 200;
  // A pull: how far past its top the page is for a Sync, how long after
  // its last scroll it is at rest, and the most it has to come back in
  // once the finger is up.
  var PULL_PX = 72, REST_MS = 100, BOUNCE_MS = 1000;
  // The mark's answer to a Sync: one retrace (shell.css mark-retrace),
  // the most it waits for the list after the sync has ended, how long its
  // end shows, and how long the line says there is no new mail.
  var LOOP_MS = 1500, ANSWER_MS = 4000, ENDING_MS = 800, NONE_MS = 2000;

  var CHANGED = 'The list changed: nothing done';
  var ERASED = "This phone's copy was erased: reopen pneu to act on mail.";
  var CHECKING = 'Checking with the server…';
  var UNCHECKED = 'Not checked with the server: it needs a connection.';

  // outcome is what a write's answer says, by its body and never its
  // status alone (tag.go failed, uncertain, undoFail; correct.go): 'done',
  // 'refused' (nothing was written) or 'unknown' (it may have been: the
  // server says uncertain, or nothing of pneu's came back). a is null or
  // {status, retry, data}, data null unless pneu's JSON.
  function outcome(a) {
    var d = a && a.data;
    if (!d || typeof d !== 'object') return 'unknown';
    if (d.ok === true) return 'done';
    return typeof d.error === 'string' && d.error !== 'uncertain' ? 'refused' : 'unknown';
  }

  // cannot is why a row can't act, '' when it can: s is {erased, going
  // (what the page says as it leaves, or ''), vouched, checking, lacks
  // (the accounts the server couldn't read, when that is why its answer
  // isn't what is drawn; or null)}, heavy the row's, tooMany triage.js's
  // words.
  function cannot(s, heavy, tooMany) {
    if (s.erased) return ERASED;
    if (s.going) return s.going;
    if (!s.vouched && s.lacks) return "The server couldn't read " + s.lacks.join(', ') + ", so this list isn't checked.";
    if (!s.vouched) return s.checking ? CHECKING : UNCHECKED;
    return heavy ? tooMany : '';
  }

  // flagOf is the mark a write puts on its row (pneuList.marked).
  var FLAGS = { star: ['flagged', true], unstar: ['flagged', false], unread: ['unread', true], read: ['unread', false] };
  function markOf(row, action) {
    var f = Object.prototype.hasOwnProperty.call(FLAGS, action) ? FLAGS[action] : null;
    if (!f) return { account: row.account, thread: row.thread, gone: true };
    return { account: row.account, thread: row.thread, flag: f[0], on: f[1] };
  }

  // handed is a toast left by another page (app.js flashLater) as it is
  // now: {text, kind, undo: {id, until} or null, ms}, or null when there
  // is none or its time is up.
  function handed(json, now) {
    var v = null;
    try { v = JSON.parse(json); } catch (e) { return null; }
    if (!v || typeof v !== 'object' || typeof v.text !== 'string') return null;
    var kind = v.kind === 'error' ? 'error' : '';
    var u = v.undo;
    if (u) {
      if (typeof u.id !== 'string' || !/^[0-9a-f]{1,64}$/.test(u.id) || typeof u.until !== 'number' || !(u.until > now)) return null;
      return { text: v.text, kind: kind, undo: { id: u.id, until: u.until }, ms: Math.min(u.until - now, UNDO_MS) };
    }
    return now - v.at < SAID_MS ? { text: v.text, kind: kind, undo: null, ms: 0 } : null;
  }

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

  function encoded(ids) { return ids.map(encodeURIComponent).join(' '); }

  // start wires it to page (shell.js show): page.els {rows, status, and
  // the controls and their sheets: toViews, toFind, toCompose,
  // views, find;
  // and navMark and ink, the marks a pull draws: the navigation row's,
  // and the empty list's};
  // rows() the drawn [{li, row}]; stands(row), the row still drawn with
  // the ids it had; state() for cannot; mark(m) and unmark(m); was(row), a
  // function giving row as a write now asked for is sent on it; asked() and
  // ended(), each write once, and telling(), its outcome is about to be
  // said; ease(), a hold may have ended; checkIn(); begun(), how many
  // check-ins have begun;
  // visit(to, line), the way to an online list, line what it says when
  // there is no connection; write(), the way to compose's card online; reached(), pneu answered; said(), what
  // syncing() or look() says has changed; erasing(target), a tap in the
  // views sheet was its Erase row's or its question's, and was done.
  function start(page) {
    var tri = window.Pneu.triage, touch = window.Pneu.touch, attn = window.Pneu.attn, resume = window.Pneu.resume;
    var dead = false;

    // ---- storage -------------------------------------------------------------

    function storage(f) {
      try { return f(window.sessionStorage); } catch (e) { return null; }
    }
    function loadStack() { return tri.parse(storage(function (s) { return s.getItem(UNDO_KEY); })); }
    function saveStack(st) { storage(function (s) { s.setItem(UNDO_KEY, JSON.stringify(st)); }); }

    // own is this page's entries by id, for a tab whose storage refused
    // them, each with the mark its write put on the list. As many as the
    // server's ring holds.
    var own = Object.create(null), order = [];
    function keep(e, mark) {
      if (!own[e.id]) order.push(e.id);
      own[e.id] = { entry: e, mark: mark };
      if (order.length > tri.UNDO_CAP) delete own[order.shift()];
    }
    function drop(id) {
      delete own[id];
      order = order.filter(function (x) { return x !== id; });
    }

    // ---- the toast --------------------------------------------------------------

    // toast is the Undo showing, {id, until}, or null. said is the toast
    // showing, {bare, kind, ends}: bare its words without mail's, '' when
    // it has none to show. muted: an Erase has begun, and bare is all that
    // shows.
    var toast = null, hide = 0, said = null, muted = false;
    function quiet() {
      clearTimeout(hide);
      toast = null;
      said = null;
      page.els.status.setAttribute('class', '');
    }
    function flash(text, kind, undoable, ms, bare) {
      if (dead) return;
      if (bare === undefined) bare = text;
      if (muted) text = bare;
      if (!text) return;
      clearTimeout(hide);
      toast = undoable || null;
      ms = ms > 0 ? ms : toast ? UNDO_MS : kind === 'error' ? ERROR_MS : SAID_MS;
      said = { bare: bare, kind: kind, ends: Date.now() + ms };
      var msg = document.createElement('span');
      msg.setAttribute('class', 'msg');
      msg.textContent = text;
      var parts = [msg];
      if (toast) {
        var mine = toast, b = document.createElement('button');
        b.setAttribute('type', 'button');
        b.setAttribute('class', 'undo');
        b.textContent = 'Undo';
        b.addEventListener('click', function () {
          if (toast !== mine) return;
          quiet();
          if (Date.now() >= mine.until) flash('Too late to undo');
          else undo(mine.id);
        });
        parts.push(b);
      }
      page.els.status.replaceChildren.apply(page.els.status, parts);
      page.els.status.setAttribute('class', kind === 'error' ? 'show error' : 'show');
      hide = setTimeout(quiet, ms);
    }
    function undoFor(id) { return id ? { id: id, until: Date.now() + UNDO_MS } : null; }

    // takeFlash shows a toast another page left for this one. An Archive
    // all's Undo is several requests, which the shell never sends: its
    // words show without it. Its words may be mail's; its entry's action
    // says what it was without them, and attention's name none (attn.js).
    function takeFlash() {
      var v = handed(storage(function (s) {
        var x = s.getItem(FLASH_KEY);
        s.removeItem(FLASH_KEY);
        return x;
      }), Date.now());
      if (!v) return;
      var e = v.undo && tri.take(loadStack(), v.undo.id).entry;
      flash(v.text, v.kind, e && e.sweep ? null : v.undo, v.ms, !e ? '' : e.action === 'attention' || e.action === 'rule' ? v.text : tri.label(e.action));
    }

    // carry hands the Undo showing to the document a reload brings, in the
    // action's words alone, and only once its entry is read back from the
    // tab: without it the Undo would find nothing. This page's own toast
    // then goes (leaving), so a tap here can't take the entry from it.
    function carry() {
      if (!toast || !(toast.until > Date.now()) || !tri.take(loadStack(), toast.id).entry) return;
      var json = JSON.stringify({ text: said.bare, at: Date.now(), kind: '', undo: { id: toast.id, until: toast.until } });
      storage(function (s) { s.setItem(FLASH_KEY, json); });
    }

    function takeBack(from) {
      storage(function (s) { if (from && s.getItem(touch.FROM_KEY) === from) s.removeItem(touch.FROM_KEY); });
    }

    // there asks whether path is there, before a page that may have no
    // connection goes to it: 'yes' for a 200 of pneu's, 'no' for another
    // answer of its (a redirect is one), 'none' for none within ms, by the
    // clock. A page's HEAD marks nothing read.
    function there(path, ms) {
      var ctl = new AbortController(), timer = 0, until = Date.now() + ms;
      var late = new Promise(function (resolve) {
        timer = setTimeout(function () {
          ctl.abort();
          resolve('none');
        }, ms);
      });
      var asked = fetch(path, { method: 'HEAD', cache: 'no-store', credentials: 'same-origin', redirect: 'manual', signal: ctl.signal }).then(function (res) {
        if (res.type === 'opaqueredirect') return 'no';
        if (res.type !== 'basic' || !res.headers.get('Pneu-Instance')) return 'none';
        return res.status === 200 ? 'yes' : 'no';
      }, function () { return 'none'; });
      return Promise.race([asked, late]).then(function (how) {
        clearTimeout(timer);
        return Date.now() < until ? how : 'none';
      });
    }

    // ---- writes -------------------------------------------------------------------

    // limit is WRITE_MS from now: {signal, over, end}. A page that was
    // suspended can run another timer before this one, so over asks the
    // clock.
    function limit() {
      var ctl = new AbortController(), until = Date.now() + WRITE_MS;
      var timer = setTimeout(function () { ctl.abort(); }, WRITE_MS);
      return { signal: ctl.signal, over: function () { return Date.now() >= until; }, end: function () { clearTimeout(timer); } };
    }

    // send posts one form: {status, retry, data}, or null when no answer
    // of pneu's came, within by (its own limit with none).
    function send(url, body, by) {
      var own = by || limit();
      return fetch(url, { method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'manual',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }, body: body, signal: own.signal }).then(function (res) {
        var type = (res.headers.get('Content-Type') || '').split(';')[0].trim().toLowerCase();
        if (res.type !== 'basic' || res.redirected || !res.headers.get('Pneu-Instance') || type !== 'application/json') return null;
        return res.text().then(function (t) { return { status: res.status, retry: res.headers.get('Retry-After'), data: JSON.parse(t) }; });
      }).catch(function () { return null; }).then(function (a) {
        if (!by) own.end();
        return a;
      });
    }

    // attempt is send, and once more when the mail database was locked:
    // that wrote nothing, and is the only answer ever followed by a
    // second request. Both and the wait between are within one limit.
    function attempt(url, body) {
      var by = limit();
      return send(url, body, by).then(function (a) {
        if (!a || a.status !== 503 || !a.data || a.data.error !== 'locked' || dead) return a;
        flash('Mail database busy, retrying…');
        return new Promise(function (resolve) {
          setTimeout(resolve, tri.retryAfter(a.retry));
          by.signal.addEventListener('abort', resolve);
        }).then(function () {
          return dead || by.over() ? a : send(url, body, by);
        });
      }).then(function (a) {
        by.end();
        page.telling();
        return a;
      });
    }

    // The writes run one at a time, in the order asked. out counts those
    // asked for and not ended, page's the same (asked, ended): a refresh
    // that overlapped one adopts nothing. One whose turn comes after a
    // retire isn't sent. writing is what the one whose request is out
    // writes, {account, thread (null: any, a rule's)}, and as it ends the
    // events that came meanwhile are weighed (onView) with its own entry
    // among the others, before page hears: the page may go.
    var chain = Promise.resolve(), writing = null;
    function enqueue(job) {
      page.asked();
      chain = chain.then(function () { return dead ? null : job(); }).catch(function () {}).then(function () {
        writing = null;
        heard.splice(0).forEach(onView);
        page.ended();
      });
    }

    // remember keeps what the server can undo; resp.id is absent when it
    // wrote nothing. The entry is app.js's, so either page undoes it.
    function remember(resp, row, prev, mark) {
      if (typeof resp.id !== 'string' || !resp.id) return '';
      var e = { id: resp.id, action: resp.action, account: row.account, thread: row.thread, prev: prev, at: Date.now(), epoch: resp.epoch, gen: resp.gen };
      saveStack(tri.push(loadStack(), e));
      keep(e, mark);
      return resp.id;
    }

    // write sends one action on row: mark, if it has one, shows at once
    // and ends if the server refuses it or may not have done it. prev(r)
    // is what its entry keeps of the row as the server had it when the
    // write was sent (page.was). what names the action in a failure's
    // words, words(resp, subject) is a success's, with the row's subject
    // or with none.
    function write(url, body, row, prev, mark, what, words) {
      var sentOn = page.was(row);
      enqueue(function () {
        var r = sentOn(), before = r && prev(r);
        writing = { account: row.account, thread: url === '/attention/rule' ? null : row.thread };
        return attempt(url, body).then(function (a) {
          if (dead) return;
          var how = outcome(a);
          if (how !== 'done') {
            if (mark) page.unmark(mark);
            flash(how === 'refused' ? what + ' failed: ' + a.data.error : tri.uncertainLine(what), 'error');
            return;
          }
          applied(a.data);
          flash(words(a.data, row.subject), '', undoFor(remember(a.data, row, before, mark)), 0, words(a.data, ''));
        });
      });
      if (mark) page.mark(mark);
    }

    // undo takes back the entry id names and no other.
    function undo(id) {
      enqueue(function () {
        var had = own[id] || null, p = tri.take(loadStack(), id), e = p.entry || had && had.entry;
        if (!e || e.sweep) { flash('Nothing to undo'); return null; }
        drop(id);
        if (p.entry) saveStack(p.stack);
        writing = { account: e.account, thread: e.action === 'rule' ? null : e.thread };
        return attempt('/tag', tri.body('undo', { id: id })).then(function (a) {
          if (dead) return;
          var d = a && a.data;
          if (outcome(a) === 'done') {
            applied(d);
            // With no ids it restored nothing (attention's kept): the mark
            // stands until the check-in draws the truth.
            if (had && had.mark && Array.isArray(d.ids) && d.ids.length > 0) page.unmark(had.mark);
            flash(d.undid === 'attention' || d.undid === 'rule' ? attn.undoText(e.action, d) : 'Undid ' + e.action);
            return;
          }
          if (d && d.spent === true) { flash(tri.NOTHING_LEFT); return; }
          var left = tri.undoOutcome(a ? a.status : 0, d ? d.undo : '');
          if (left === 'gone') { flash('Nothing to undo (the server no longer has it)', 'error'); return; }
          if (left === 'later') {
            saveStack(tri.push(loadStack(), e));
            keep(e, had && had.mark);
          }
          flash(outcome(a) === 'refused' ? 'Undo failed: ' + d.error : tri.uncertainLine('Undo'), 'error');
        });
      });
    }

    // ---- a row's sheet and the chooser -----------------------------------------

    function why(row) { return cannot(page.state(), row.heavy, tri.TOO_MANY); }

    // refuses says why nothing can be done to row any more, if so: it
    // can't act, or what the sheet or the chooser was opened on isn't
    // what is drawn.
    function refuses(row) {
      var line = !page.stands(row) && !page.state().erased ? CHANGED : why(row);
      if (line) flash(line, 'error');
      return !!line;
    }

    // sheet is the open sheet: {row, li, why, open (touch.js's handle)}.
    // What it acts on is row, as drawn when it opened. One that can't act opens with the reason and
    // no items, and a new one takes its place when that changes: with the
    // items, its arming is its own, so a press already down picks nothing.
    var sheet = null;
    function openSheet(row, li) {
      unpull();
      var mine = sheet = { row: row, li: li, why: why(row), open: null };
      mine.open = touch.sheet({
        label: 'Actions', title: row.subject, note: mine.why,
        items: mine.why ? [] : touch.rowActions({ flagged: row.flagged, unread: row.unread, attn: row.attn }, 'inbox'),
        pick: function (act) { pick(act, row, li); },
        closed: function () {
          if (sheet === mine) sheet = null;
          page.ease();
        },
      });
    }
    // standing is the row li is, while it still stands; null for one being
    // taken away, or let go past the limit: that one is out of sight until
    // new rows are drawn, whatever became of its write.
    function standing(li) {
      var x = dead || li.getAttribute('data-swipe') === 'gone' ? null : page.rows().filter(function (r) { return r.li === li; })[0];
      return x && page.stands(x.row) ? x.row : null;
    }
    function openOn(li) {
      var row = standing(li);
      if (row) openSheet(row, li);
    }

    // pick does act to row, as the sheet's item and the swipe ask: true
    // once its write is asked for.
    function pick(act, row, li) {
      if (dead || refuses(row)) return false;
      if (act === 'attention') { choose(row, li); return false; }
      var args = tri.tagArgs(act, { account: row.account, threadIds: encoded(row.ids.concat(row.rest)), msgids: encoded(row.ids) }, 'row', true);
      if (args.refuse) { flash(args.refuse, 'error'); return false; }
      write('/tag', tri.body(act, args), row, function (r) { return { unread: r.unread, flagged: r.flagged }; }, markOf(row, act), tri.verb(act),
        function (resp, subject) { return touch.doneText(tri.label(act), subject); });
      return true;
    }

    function choose(row, li) {
      if (!row.attn) return;
      attn.open({
        kind: 'list', el: li, account: row.account, thread: row.thread, ids: encoded(row.ids), msgid: encodeURIComponent(row.msg),
        level: row.attn, by: row.by, subject: row.subject,
      }, null, {
        set: function (id, level) {
          if (dead || refuses(row)) return;
          write('/attention', attn.body(row.account, id.ids, level), row, function (r) { return { attn: r.attn, by: r.by }; },
            attn.leaves('inbox', level) ? markOf(row, 'attention') : null, 'Attention', function (resp) { return attn.doneText(resp); });
        },
        rule: function (id, p, level) {
          if (dead || refuses(row)) return;
          var b = new URLSearchParams();
          b.set('token', p.token);
          b.set('level', level);
          write('/attention/rule', b.toString(), row, function () { return null; }, null, 'Making the rule', function (resp) { return attn.doneText(resp, p); });
        },
        flash: flash,
        onClose: page.ease,
      });
    }

    // swiped is the row a finger is taking left, or one on its way back:
    // {row, li, link, ground (what it uncovers), timer}. It holds the page
    // until it is back where it was (home). One that is taken is the
    // mark's from then on, and the rows drawn next are new ones: until
    // then it is out of sight, its gap closed by the mark, or at once
    // under Reduce Motion.
    var swiped = null;
    function home() {
      var s = swiped;
      if (!s) return;
      swiped = null;
      clearTimeout(s.timer);
      s.ground.remove();
      s.li.removeAttribute('data-swipe');
      s.link.style.transform = '';
      page.ease();
    }
    // inSight: the list is one a gesture may be made on. An Erase ends that
    // for the load.
    function inSight() { return !dead && !page.state().erased && document.visibilityState === 'visible'; }
    var press = touch.hold(page.els.rows, 'li.row', openOn, {
      room: function (li) { return { page: window.innerWidth, row: inSight() && standing(li) ? li.offsetWidth : 0 }; },
      start: function (li) {
        var row = standing(li);
        if (!row || !inSight()) return false;
        home();
        unpull();
        var ground = document.createElement('span');
        ground.setAttribute('class', 'ground');
        ground.appendChild(touch.icon('archive'));
        swiped = { row: row, li: li, link: li.children[0], ground: ground, timer: 0 };
        li.appendChild(ground);
        return true;
      },
      move: function (far, past) {
        swiped.li.setAttribute('data-swipe', past ? 'past' : 'on');
        swiped.link.style.transform = 'translateX(' + far + 'px)';
      },
      end: function (go) {
        var s = swiped, still = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        if (go && pick('archive', s.row, s.li)) {
          swiped = null;
          s.li.setAttribute('data-swipe', 'gone');
          s.link.style.transform = 'translateX(-100%)';
          if (still) s.li.setAttribute('hidden', '');
          return;
        }
        s.li.setAttribute('data-swipe', 'back');
        s.link.style.transform = 'translateX(0)';
        if (still) home();
        else s.timer = setTimeout(home, BACK_MS);
      },
    });
    // letGo ends a press or a swipe as nothing, the row back at once.
    function letGo() {
      press.cancel();
      home();
    }

    // ---- the pull --------------------------------------------------------------------

    // A pull draws pneu's mark as the page goes: the navigation row's,
    // or with no rows the empty list's own, whose ink traces over its
    // faint copy. Its walls are drawn along the stroke from the stem's
    // foot by the distance (their pathLength is 1, so an offset of 1 is
    // none of the mark and 0 all of it), whole where the pull is a Sync,
    // which pops it (data-pull, shell.js say). Nothing here stops or makes
    // a scroll. Once the finger is up it holds the page until it is back.
    // It begins and goes on only while a Sync would be taken (its own is
    // out once it has crossed) and nothing covers the list (pulls).
    var pull = new Pull(), drew = null, lacks = 100, popped = false, bounce = 0;
    function dash(el, now) {
      el.style.strokeDashoffset = now === 100 ? '' : String(now / 100);
    }
    function drawPull() {
      var at = page.rows().length > 0 ? page.els.navMark.children[0] : page.els.ink;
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
      // A pull on the row's mark as it fades draws at once, not under the
      // fade.
      var fading = pull.far > 0 && ending === 'fade';
      if (fading) {
        clearTimeout(endTimer);
        ending = null;
      }
      if (fading || pull.crossed !== popped) {
        popped = pull.crossed;
        page.said();
      }
    }
    function unpull() {
      pull.end();
      drawPull();
      page.ease();
    }
    function pulls() { return inSight() && !page.state().going && (!asking || pull.crossed) && !swiped && !covered(); }
    // pulled looks at the page, by look: whether the pull has crossed.
    function pulled(look) {
      var back = pull.back;
      if ((pull.on || back) && !pulls()) unpull();
      if (look()) resync();
      if (back && !pull.back) unpull();
      else drawPull();
    }
    var watched = { capture: true, passive: true };
    window.addEventListener('touchstart', function (e) {
      clearTimeout(bounce);
      pull.end(); // and with it that the one before had crossed
      pull.down(e.touches.length, window.scrollY, Date.now(), pulls());
      drawPull();
    }, watched);
    window.addEventListener('scroll', function () {
      pulled(function () { return pull.scroll(window.scrollY, Date.now()); });
    }, watched);
    // The last of the way can come with no scroll before the lift.
    window.addEventListener('touchend', function () {
      pulled(function () { return pull.look(window.scrollY); });
      pull.up();
      if (pull.back) bounce = setTimeout(unpull, BOUNCE_MS);
    }, watched);
    window.addEventListener('touchcancel', unpull, watched);

    // ---- the floating controls ------------------------------------------------------

    // The two sheets are the document's own and stay in it, each open or
    // not. A tap on a view closes its sheet first, for the page to leave.
    // The views sheet's Erase row and its question are shell.js's
    // (page.erasing), which closes the sheet only for an Erase.
    var views = page.els.views, find = page.els.find, words = find.querySelector('input');
    function closing(d) {
      return function (e) {
        if (d === views && page.erasing(e.target)) return;
        if (e.target.closest('button.cancel') || e.target.closest('a[href]')) d.close();
        if (e.target.closest('[aria-current="page"]')) e.preventDefault(); // it is here
      };
    }
    [views, find].forEach(function (d) {
      touch.armed(d, closing(d));
      d.addEventListener('close', page.ease);
    });
    page.els.toViews.addEventListener('click', function () {
      if (dead || views.open) return;
      unpull();
      views.showModal();
      views.querySelector('[aria-current="page"]').focus({ preventScroll: true });
    });
    page.els.toFind.addEventListener('click', function () {
      if (dead || find.open) return;
      unpull();
      find.showModal();
      words.focus();
      words.select();
    });
    // Compose goes online (docs/phone-compose.md, section 9): the shell
    // keeps no draft.
    page.els.toCompose.addEventListener('click', function () {
      if (dead) return;
      unpull();
      page.write();
    });
    // The document's policy lets no form go anywhere.
    find.querySelector('form').addEventListener('submit', function (e) {
      e.preventDefault();
      var q = words.value.trim();
      find.close();
      if (q) page.visit('/search?q=' + encodeURIComponent(q), 'Search needs a connection.');
    });

    // asking: a Sync tapped is on its way. over names the accounts whose
    // sync ended meanwhile, before its answer. left are the accounts it
    // queued whose end hasn't come, each {name, till}: past its own till,
    // by the clock, one isn't waited for, and leftTimer says so.
    var asking = false, over = [], left = [], leftTimer = 0;
    function still() {
      left = left.filter(function (x) { return Date.now() < x.till; });
      return left;
    }
    function leftNext() {
      clearTimeout(leftTimer);
      if (still().length === 0) return;
      leftTimer = setTimeout(function () {
        leftNext();
        // The last account it waited on had no word of its end.
        if (tide && !asking && still().length === 0) tide.failed = true;
        page.said();
      }, Math.min.apply(null, left.map(function (x) { return x.till; })) - Date.now());
    }
    function not(names) { return function (x) { return names.indexOf(x.name) < 0; }; }
    function synced(name) {
      if (asking) over.push(name);
      if (still().every(not([name]))) return;
      left = left.filter(not([name]));
      leftNext();
      if (left.length === 0) viewed();
      page.said();
    }
    function checkFor(names) {
      var till = Date.now() + SYNC_MS;
      left = still().filter(not(names)).concat(names.map(function (n) { return { name: n, till: till }; }));
      leftNext();
    }
    function resync() {
      if (dead || asking) return;
      asking = true;
      over = [];
      begin();
      page.said();
      postSync().then(function (a) {
        if (dead) return;
        asking = false;
        var how = outcome(a), queued = how === 'done' && Array.isArray(a.data.queued) ? a.data.queued : [];
        var yet = queued.filter(function (n) { return over.indexOf(n) < 0; });
        if (how === 'done') page.reached();
        if (yet.length > 0) checkFor(yet);
        else if (queued.length > 0) viewed();
        // Nothing was synced, and nothing it asked for before is waited on.
        if (tide && queued.length === 0 && still().length === 0) tide.failed = true;
        if (how === 'refused') flash('Sync failed: ' + a.data.error, 'error');
        else if (how !== 'done') flash('Sync needs a connection.', 'error');
        else if (queued.length === 0) flash(tri.spacedLine(a.data.wait));
        page.said();
      });
    }

    // ---- the mark's answer -------------------------------------------------------------

    // tide is a Sync's mark from its ask until its answer is drawn, null
    // when there is none: at, when it began, and with it the retrace (each
    // LOOP_MS from then is the mark whole again); big, the list was empty,
    // so the empty mark is what moves; before, the threads drawn then;
    // fresh, a thread not among them has been drawn since; failed, the
    // sync was refused, had no answer, timed out, or a check-in after it
    // couldn't say; quiet, when nothing it asked for was out any more
    // (0 while some is), and begun, the check-ins begun by then; checked,
    // one begun after that has ended with the list as the server has it;
    // end, the retrace's end once the answer is known (0 before).
    // ending is the answer showing: the empty mark's ('new' or 'done'),
    // or the row's mark fading whole ('fade'); and noneUntil until when
    // the line says there is no new mail.
    var tide = null, tideTimer = 0, ending = null, endTimer = 0, noneUntil = 0, noneTimer = 0;
    function threadKeys() { return page.rows().map(function (x) { return x.row.account + '/' + x.row.thread; }); }
    function begin() {
      clearTimeout(endTimer);
      clearTimeout(noneTimer);
      ending = null;
      noneUntil = 0;
      if (tide) {
        // A Sync asked while the last one's accounts are still out: the
        // retrace goes on, and waits for this one too.
        tide.failed = tide.checked = false;
        tide.quiet = tide.end = 0;
        return;
      }
      tide = { at: Date.now(), big: page.rows().length === 0, before: threadKeys(), fresh: false, failed: false, quiet: 0, begun: 0, checked: false, end: 0 };
    }
    function moving() { return !window.matchMedia('(prefers-reduced-motion: reduce)').matches; }
    // tend moves the tide on by the clock and what is known, and has a
    // timer for its next step; it draws nothing (shell.js say asks it, by
    // look). While the Sync is out it waits. Once it isn't, the answer is
    // known when the sync failed, a new thread was drawn, a check-in begun
    // since has ended, or ANSWER_MS have passed; then the retrace ends
    // where the mark is whole, at the end of the cycle it is in (at once
    // under Reduce Motion, which has none).
    function tend() {
      clearTimeout(tideTimer);
      if (!tide) return;
      var now = Date.now();
      if (asking || still().length > 0) {
        tide.quiet = tide.end = 0;
        return;
      }
      if (!tide.quiet) {
        tide.quiet = now;
        tide.begun = page.begun();
      }
      if (!tide.end) {
        if (!tide.failed && !tide.fresh && !tide.checked && now < tide.quiet + ANSWER_MS) {
          later(tide.quiet + ANSWER_MS - now);
          return;
        }
        tide.end = moving() ? tide.at + Math.max(1, Math.ceil((now - tide.at) / LOOP_MS)) * LOOP_MS : now;
      }
      if (now < tide.end) {
        later(tide.end - now);
        return;
      }
      finish(now);
    }
    function later(ms) {
      tideTimer = setTimeout(function () {
        if (dead) return;
        tend();
        page.said();
      }, ms);
    }
    // finish ends the tide with its answer: new mail pops the empty mark
    // once, and it fades as the rows arrive; anything else fades its ink;
    // the row's mark, with rows, fades whole either way.
    // A check-in that found nothing new has the line say so, once; a sync
    // that failed or couldn't be checked says nothing more.
    function finish(now) {
      var t = tide;
      tide = null;
      ending = !t.big ? 'fade' : t.fresh ? 'new' : 'done';
      endTimer = setTimeout(function () {
        ending = null;
        if (!dead) page.said();
      }, ENDING_MS);
      if (!t.fresh && t.checked && !t.failed) {
        noneUntil = now + NONE_MS;
        noneTimer = setTimeout(function () { if (!dead) page.said(); }, NONE_MS);
      }
    }
    // dropTide ends the tide with no answer: the page left the front, or
    // retired.
    function dropTide() {
      clearTimeout(tideTimer);
      clearTimeout(endTimer);
      clearTimeout(noneTimer);
      tide = ending = null;
      noneUntil = 0;
    }

    // ---- the stream -----------------------------------------------------------------

    // done names the writes this page applied by their place in the
    // server's view generation; heard holds the events that came while one
    // was out and aren't known to be this page's, for its end.
    var done = Object.create(null), doneOrder = [], heard = [];
    function applied(d) {
      var k = tri.appliedKey(d.epoch, d.gen);
      if (done[k]) return;
      done[k] = true;
      doneOrder.push(k);
      if (doneOrder.length > 200) delete done[doneOrder.shift()];
    }

    // mayBeOurs: ev may be of the write whose request is out. This page
    // names no window, so one that names any isn't, nor is one whose
    // threads leave out what the write is on.
    function mayBeOurs(ev) {
      if (!writing || ev.from) return false;
      if (writing.thread !== null) return tri.names(ev, writing);
      return Array.isArray(ev.threads) && ev.threads.some(function (t) { return !!t && t.account === writing.account; });
    }

    // onView marks the undo entries whose thread was written elsewhere
    // since, the tab's and this page's own, and says so when the toast's
    // is one. With a write out it does so again at the write's end, whose
    // entry is still to come; one that may be of that write does it only
    // then, when its place is known.
    function onView(ev) {
      if (dead || done[tri.appliedKey(ev.epoch, ev.gen)]) return;
      if (writing) heard.push(ev);
      if (mayBeOurs(ev)) return;
      var id = toast ? toast.id : '', until = toast ? toast.until : 0;
      var turned = function () {
        var e = tri.take(loadStack(), id).entry;
        return !!(e && e.conflict) || !!own[id] && !!own[id].entry.conflict;
      };
      var was = turned(), st = loadStack(), now = tri.undoConflicts(st, ev, null);
      if (now !== st) saveStack(now);
      order.forEach(function (k) { own[k].entry = tri.undoConflicts([own[k].entry], ev, null)[0]; });
      if (!toast || was || !turned() || !(until > Date.now())) return;
      flash('Changed elsewhere · Undo takes yours back anyway', '', { id: id, until: until }, until - Date.now());
    }

    var viewTimer = null, viewFrom = 0;
    function viewed() {
      var now = Date.now();
      if (viewTimer === null) viewFrom = now;
      clearTimeout(viewTimer);
      viewTimer = setTimeout(function () {
        viewTimer = null;
        page.checkIn();
      }, Math.max(0, Math.min(VIEW_MS, viewFrom + VIEW_MOST_MS - now)));
    }

    function data(e) {
      try { return JSON.parse(e.data); } catch (err) { return null; }
    }
    function open(onHello) {
      var es = new EventSource('/events');
      es.addEventListener('hello', function (e) { if (!dead) onHello(data(e)); });
      es.addEventListener('view', function (e) {
        var ev = data(e);
        if (dead || !ev || typeof ev.epoch !== 'string' || typeof ev.gen !== 'number') return;
        onView(ev);
        viewed();
      });
      // A sync's end; a push's, which sends labels, isn't one.
      es.addEventListener('sync', function (e) {
        var d = data(e);
        if (!dead && d && d.op !== 'push') synced(d.account);
      });
      return es;
    }
    function postSync() { return send('/sync', ''); }
    var askSync = resume.syncer({
      last: function () { return Number(storage(function (s) { return s.getItem(SYNC_KEY); })) || 0; },
      ack: function (t) { if (!dead) storage(function (s) { s.setItem(SYNC_KEY, String(t)); }); },
      post: function () {
        if (dead) return Promise.reject(new Error('retired'));
        return postSync().then(function (a) {
          if (outcome(a) !== 'done') throw new Error('not queued');
          return { queued: Array.isArray(a.data.queued) && a.data.queued.length > 0, wait: a.data.wait };
        });
      },
      later: function (f, ms) { return setTimeout(function () { if (!dead) f(); }, ms); },
      now: Date.now,
    }, SYNC_GAP);

    // covered: a sheet is over the list, whatever opened it.
    function covered() { return !!sheet || touch.active() || attn.active() || views.open || find.open; }
    function holding() { return covered() || !!swiped || pull.far > 0; }

    // stream is resume.js's, made once the page has been shown.
    var stream = null;
    return {
      holding: holding,
      // syncing is what a Sync asked for is checking: null for nothing,
      // its accounts, or none named while its answer is out.
      syncing: function () { return still().length > 0 ? left.map(function (x) { return x.name; }) : asking ? [] : null; },
      // look is how the marks stand, for shell.js say: mark, what moves
      // (loop, the row's mark retracing; big, the empty mark's ink; fade,
      // the row's mark at its end; new or done, the empty mark's answer;
      // null), pull, a pull has crossed
      // into a Sync, and none, the line is to say there is no new mail.
      look: function () {
        tend();
        return { mark: tide ? (tide.big ? 'big' : 'loop') : ending, pull: popped, none: Date.now() < noneUntil };
      },
      // checked: a check-in, the id'th begun (page.begun), has ended, how:
      // ok (the list drawn is the server's), held (what it brought waits
      // for a hold to end), or failed (it couldn't say).
      checked: function (id, how) {
        if (dead || !tide || !tide.quiet || id <= tide.begun) return;
        if (how === 'ok') tide.checked = true;
        else if (how === 'failed') tide.failed = true;
        else return;
        page.said();
      },
      // drawn: the rows on the page are new ones. Each has the button a
      // hold's sheet opens from for whoever can only click (VoiceOver, a
      // keyboard), never drawn, as the online rows do.
      drawn: function () {
        letGo();
        if (tide && !tide.fresh) {
          var before = tide.before;
          tide.fresh = threadKeys().some(function (k) { return before.indexOf(k) < 0; });
          if (tide.fresh) later(0);
        }
        page.rows().forEach(function (x) {
          var b = document.createElement('button');
          b.setAttribute('type', 'button');
          b.setAttribute('class', 'acts');
          b.setAttribute('aria-label', 'Actions');
          b.addEventListener('click', function () { openOn(x.li); });
          x.li.appendChild(b);
        });
      },
      // changed: what state() says may have. The open sheet follows it.
      changed: function () {
        if (!dead && sheet && why(sheet.row) !== sheet.why) openSheet(sheet.row, sheet.li);
      },
      // shown: the page's first frame is on the screen.
      shown: function () {
        if (dead || stream) return;
        storage(function (s) { s.setItem(touch.SHELL_KEY, '1'); });
        takeFlash();
        stream = resume.create({ open: open, close: function (es) { es.close(); }, hello: function () { page.checkIn(); }, back: askSync }, document.visibilityState !== 'visible');
        stream.start();
      },
      away: function () {
        press.away();
        letGo();
        unpull();
        dropTide();
        page.said();
        if (stream) stream.pagehide();
      },
      // leaving: the page is going, to a thread with from its handoff, in
      // the place of was, what it had left for one before. stayed: it is
      // still here, so what it left is taken back.
      leaving: function (from, was) {
        if (dead) return;
        takeBack(was);
        if (from) storage(function (s) { s.setItem(touch.FROM_KEY, from); });
        carry();
        quiet();
      },
      stayed: function (from) {
        if (dead) return;
        takeBack(from);
        takeFlash();
      },
      there: there,
      say: function (text, kind) { flash(text, kind); },
      // erased: an Erase has begun. What was asked for is still sent, and
      // the toast keeps its Undo, without mail's words; the sheet and the
      // chooser close, and no row acts from here on (cannot).
      erased: function () {
        muted = true;
        letGo();
        unpull();
        if (sheet) sheet.open.close();
        attn.cancel();
        if (said && !said.bare) quiet();
        if (said) flash(said.bare, said.kind, toast, Math.max(1, said.ends - Date.now()));
      },
      back: function () {
        if (dead || !stream) return;
        takeFlash();
        stream.pageshow(true);
      },
      retire: function () {
        dead = true;
        unpull();
        dropTide();
        clearTimeout(viewTimer);
        clearTimeout(leftTimer);
        left = [];
        asking = false;
        quiet();
        if (stream && stream.current()) stream.current().close();
        attn.cancel();
        if (sheet) sheet.open.close();
        views.close();
        find.close();
        words.value = '';
        storage(function (s) { [UNDO_KEY, FLASH_KEY, SYNC_KEY, touch.FROM_KEY, touch.POP_KEY, touch.SHELL_KEY].forEach(function (k) { s.removeItem(k); }); });
      },
    };
  }

  return Object.freeze({ outcome: outcome, cannot: cannot, markOf: markOf, handed: handed, Pull: Pull, start: start,
    WRITE_MS: WRITE_MS, UNDO_MS: UNDO_MS, VIEW_MS: VIEW_MS, VIEW_MOST_MS: VIEW_MOST_MS });
})();
if (typeof module === 'object' && module.exports) module.exports = pneuAct;
