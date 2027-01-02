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
// pages' own files: toast.js, touch.js, attn.js, dialog.js, triage.js,
// resume.js.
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
  var UNDO_MS = 10000, ERROR_MS = 6000, SAID_MS = 4000, TICK_MS = 2500;
  // A run of view events is one check-in, once this has passed without
  // another, and at most this after the first.
  var VIEW_MS = 500, VIEW_MOST_MS = 3000;
  // The launch's and the returns' quiet sync, spaced across the app's
  // pages (app.js RETURN_SYNC_GAP).
  var SYNC_GAP = 20000;
  // How long a Sync asked for is said to be checking with no word of its
  // end.
  var SYNC_MS = 60000;
  // The mark's answer to a Sync: the most it waits for the list after the
  // sync has ended. Its
  // retrace and its end are touch.js's (LOOP_MS, ENDING_MS).
  var ANSWER_MS = 4000;
  // A list this long goes on past its page (shell-list.js ROWS_MAX).
  var ROWS_MAX = 50;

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
  // is none or its time is up. ico is 'tick' for something done (compose.js
  // Sent), and from the icon that gives way to it.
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
    return now - v.at < SAID_MS ? { text: v.text, kind: kind, undo: null, ms: v.ico === 'tick' ? TICK_MS : 0, ico: v.ico === 'tick' ? 'tick' : '', from: v.from === 'send' ? 'send' : '' } : null;
  }

  function encoded(ids) { return ids.map(encodeURIComponent).join(' '); }

  // start wires it to page (shell.js show): page.els {rows, status, and
  // the controls and their sheets: toViews, toFind, toCompose,
  // views, find;
  // and navMark and ink, the marks a pull draws: the navigation row's,
  // and the empty list's};
  // rows() the drawn [{li, row}]; sorted(), Later and Noise are among the
  // views; stands(row), the row still drawn with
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
    var tri = window.Pneu.triage, touch = window.Pneu.touch, attn = window.Pneu.attn, resume = window.Pneu.resume, drawn = window.Pneu.toast;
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
    // showing, {bare, kind, ends, ico}: bare its words without mail's, '' when
    // it has none to show. muted: an Erase has begun, and bare is all that
    // shows.
    var toast = null, hide = 0, said = null, muted = false;
    function quiet() {
      clearTimeout(hide);
      toast = null;
      said = null;
      page.els.status.setAttribute('class', '');
    }
    // ico is the action's, for the ring; the toast draws bare alone where
    // text begins with it, and folds into its Undo (toast.js).
    function flash(text, kind, undoable, ms, bare, ico, from) {
      if (dead) return;
      if (bare === undefined) bare = text;
      if (muted) text = bare;
      if (!text) return;
      if (!ico && kind === 'error') ico = 'alert';
      var up = !!said;
      clearTimeout(hide);
      toast = undoable || null;
      ms = ms > 0 ? ms : toast ? UNDO_MS : kind === 'error' ? ERROR_MS : SAID_MS;
      said = { bare: bare, kind: kind, ends: Date.now() + ms, ico: ico || '' };
      var btn = null;
      if (toast) {
        var mine = toast;
        btn = { label: 'Undo', until: mine.until, total: UNDO_MS, hold: !ico ? 0 : text === bare ? drawn.READ_MS : drawn.HOLD_MS, run: function () {
          if (toast !== mine) return;
          quiet();
          if (Date.now() >= mine.until) flash('Too late to undo');
          else undo(mine.id);
        } };
      }
      drawn.show(page.els.status, { text: text, short: bare, ico: ico, undo: btn, from: from }, up);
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
      flash(v.text, v.kind, e && e.sweep ? null : v.undo, v.ms, !e ? '' : e.action === 'attention' || e.action === 'rule' ? v.text : tri.label(e.action), e ? drawn.iconOf(e.action) : v.ico, v.from);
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

    // stirred are the threads a write or an undo was asked for since the
    // rows drawn were adopted from the server (the page's unsettled). What
    // is drawn of one may not be the server's until then: an Undo gives a
    // star back to a thread whose bytes were adopted without it, and no
    // mark says so. A swipe on one is Archive, which loses nothing.
    var stirred = Object.create(null);
    function stir(account, thread) {
      if (!page.state().unsettled) stirred = Object.create(null);
      stirred[account + '/' + thread] = true;
    }
    function settled(row) {
      if (!page.state().unsettled) stirred = Object.create(null);
      return stirred[row.account + '/' + row.thread] !== true;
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
    // or with none; ico its toast's icon.
    function write(url, body, row, prev, mark, what, words, ico) {
      var sentOn = page.was(row);
      stir(row.account, row.thread);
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
          flash(words(a.data, row.subject), '', undoFor(remember(a.data, row, before, mark)), 0, words(a.data, ''), ico);
        });
      });
      if (mark) page.mark(mark);
    }

    // undo takes back the entry id names and no other.
    function undo(id) {
      // Whose it is is known at the tap: the stack's entry for id, or this
      // page's own.
      var mine = tri.take(loadStack(), id).entry || own[id] && own[id].entry;
      if (mine && !mine.sweep) stir(mine.account, mine.thread);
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
      if (act === 'later' || act === 'noise') return relevel(row, encoded(row.ids), touch.MOVES[act]);
      var args = tri.tagArgs(act, { account: row.account, threadIds: encoded(row.ids.concat(row.rest)), msgids: encoded(row.ids) }, 'row', true);
      if (args.refuse) { flash(args.refuse, 'error'); return false; }
      write('/tag', tri.body(act, args), row, function (r) { return { unread: r.unread, flagged: r.flagged }; }, markOf(row, act), tri.verb(act),
        function (resp, subject) { return touch.doneText(tri.label(act), subject); }, drawn.iconOf(act));
      return true;
    }

    // relevel is this thread's own level, the chooser's and a swipe right's.
    function relevel(row, ids, level) {
      write('/attention', attn.body(row.account, ids, level), row, function (r) { return { attn: r.attn, by: r.by }; },
        attn.leaves('inbox', level) ? markOf(row, 'attention') : null, 'Attention', function (resp) { return attn.doneText(resp); }, drawn.levelIcon(level));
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
          relevel(row, id.ids, level);
        },
        rule: function (id, p, level) {
          if (dead || refuses(row)) return;
          var b = new URLSearchParams();
          b.set('token', p.token);
          b.set('level', level);
          write('/attention/rule', b.toString(), row, function () { return null; }, null, 'Making the rule', function (resp) { return attn.doneText(resp, p); }, drawn.levelIcon(level));
        },
        flash: flash,
        onClose: page.ease,
      });
    }

    // inSight: the list is one a gesture may be made on. An Erase ends that
    // for the load.
    function inSight() { return !dead && !page.state().erased && document.visibilityState === 'visible'; }
    // The swipe is touch.js's (swiping), as the online lists'. It is the
    // sheet's Archive, or its Trash where the row's mail usually gets that
    // (touch.swipeAct of the snapshot's word and the row's star as drawn),
    // and only on a row nothing was asked of since its bytes came
    // (settled), through the same pick; one right sends a sorted row to
    // Later (touch.swipeRight). It holds the
    // page until the row is back where it was. One that is taken is the
    // mark's from then on, and the rows drawn next are new ones: until
    // then it is out of sight, its gap closed by the mark, or at once
    // under Reduce Motion.
    var swipes = touch.swiping(page.els.rows, 'li.row', openOn, {
      standing: function (li) { return inSight() ? standing(li) : null; },
      began: unpull,
      act: function (row) { return settled(row) ? touch.swipeAct(row.usual, row.flagged, 'inbox') : 'archive'; },
      right: function (row) { return touch.swipeRight('inbox', row.attn); },
      take: function (row, li, act) { return pick(act, row, li); },
      ended: page.ease,
    });

    // ---- the pull --------------------------------------------------------------------

    // The pull is touch.js's (pulling), as the online lists'. It draws the
    // navigation row's mark, or with no rows the empty list's own ink, and
    // begins and goes on only while a Sync would be taken (its own is out
    // once it has crossed) and nothing covers the list.
    var pull = touch.pulling({
      mark: function () { return page.rows().length > 0 ? page.els.navMark.children[0] : page.els.ink; },
      may: function (crossed) { return inSight() && !page.state().going && (!asking || crossed) && !swipes.on() && !covered(); },
      sync: function () { resync(); },
      // A pull on the row's mark as it fades draws at once, not under the
      // fade.
      unfade: function () {
        if (ending !== 'fade') return false;
        clearTimeout(endTimer);
        ending = null;
        return true;
      },
      popped: page.said,
      ended: page.ease,
    });
    function unpull() { pull.end(); }

    // The empty mark turned goes to Later or Noise (touch.js dialing), by
    // the way their taps go, while the snapshot says there are such.
    var dial = touch.dialing({
      at: function () { return inSight() && page.sorted() && page.rows().length === 0 && !page.state().going && !covered() ? touch.dialOf('inbox') : -1; },
      began: unpull,
      go: function (view) { page.visit('/' + view, 'This list needs a connection.'); },
      ended: page.ease,
    });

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
    // touch.LOOP_MS from then is the mark whole again); big, the list was empty,
    // so the empty mark is what moves; before, the threads drawn then;
    // fresh, a thread not among them has been drawn since; failed, the
    // sync was refused, had no answer, timed out, or a check-in after it
    // couldn't say; quiet, when nothing it asked for was out any more
    // (0 while some is), and begun, the check-ins begun by then; checked,
    // one begun after that has ended with the list as the server has it;
    // end, the retrace's end once the answer is known (0 before).
    // ending is the answer showing: the empty mark's ('new' or 'done'),
    // or the row's mark fading whole ('fade').
    // rows is the list as it was, for counting what is new in it, and
    // changed says one of the syncs pulled something.
    var tide = null, tideTimer = 0, ending = null, endTimer = 0;
    function rowsNow() { return page.rows().map(function (x) { return { key: x.row.account + '/' + x.row.thread, ids: x.row.ids.concat(x.row.rest), unread: x.row.unread }; }); }
    function threadKeys() { return page.rows().map(function (x) { return x.row.account + '/' + x.row.thread; }); }
    function begin() {
      clearTimeout(endTimer);
      ending = null;
      if (tide) {
        // A Sync asked while the last one's accounts are still out: the
        // retrace goes on, and waits for this one too.
        tide.failed = tide.checked = false;
        tide.quiet = tide.end = 0;
        return;
      }
      tide = { at: Date.now(), big: page.rows().length === 0, before: threadKeys(), rows: rowsNow(), changed: false, fresh: false, failed: false, quiet: 0, begun: 0, checked: false, end: 0 };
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
        tide.end = moving() ? touch.whole(tide.at, now) : now;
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
    // The toast says what came of it (tri.syncWords), but never over a
    // standing Undo or a failure; a sync that failed or couldn't be
    // checked says nothing more.
    function finish(now) {
      var t = tide;
      tide = null;
      ending = !t.big ? 'fade' : t.fresh ? 'new' : 'done';
      endTimer = setTimeout(function () {
        ending = null;
        if (!dead) page.said();
      }, touch.ENDING_MS);
      if (t.failed || !t.fresh && !t.checked || toast || said && said.kind === 'error') return;
      flash(tri.syncWords({ changed: t.changed || t.fresh, fresh: tri.newMail(t.rows, rowsNow(), page.rows().length >= ROWS_MAX) }).text, '', null, TICK_MS, undefined, 'tick');
    }
    // dropTide ends the tide with no answer: the page left the front, or
    // retired.
    function dropTide() {
      clearTimeout(tideTimer);
      clearTimeout(endTimer);
      tide = ending = null;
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
        if (dead || !d || d.op === 'push') return;
        if (tide && d.changed === true) tide.changed = true;
        synced(d.account);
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
    function holding() { return covered() || swipes.on() || pull.far() > 0 || dial.on(); }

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
      // into a Sync.
      look: function () {
        tend();
        return { mark: tide ? (tide.big ? 'big' : 'loop') : ending, pull: pull.popped() };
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
        swipes.cancel();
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
        swipes.away();
        swipes.cancel();
        dial.cancel();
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
        swipes.cancel();
        dial.cancel();
        unpull();
        if (sheet) sheet.open.close();
        attn.cancel();
        if (said && !said.bare) quiet();
        if (said) flash(said.bare, said.kind, toast, Math.max(1, said.ends - Date.now()), said.bare, said.ico);
      },
      back: function () {
        if (dead || !stream) return;
        takeFlash();
        stream.pageshow(true);
      },
      retire: function () {
        dead = true;
        dial.cancel();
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

  return Object.freeze({ outcome: outcome, cannot: cannot, markOf: markOf, handed: handed, start: start,
    WRITE_MS: WRITE_MS, UNDO_MS: UNDO_MS, VIEW_MS: VIEW_MS, VIEW_MOST_MS: VIEW_MOST_MS });
})();
if (typeof module === 'object' && module.exports) module.exports = pneuAct;
