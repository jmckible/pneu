// The local inbox's actions (docs/phone-local.md, "Step 3: the
// contract"): a held row's sheet and the attention chooser, the writes
// they send, the toast with its Undo, and the server's event stream. It
// draws no row and reads no copy: shell.js hands it, at an admitted
// launch's show, what is drawn and whether it may act (page), and takes
// back what holds a redraw (start). Nothing here runs before that, and
// once shell.js retires every answer, timer and event is dropped.
//
// The sheet, the chooser, the words and the stream's rules are the online
// pages' own files: touch.js, attn.js, dialog.js, triage.js, resume.js.
// Mail reaches the page only as text (TestShellTextOnly). sessionStorage
// holds only the three keys the online pages share, and nothing of mail's
// words goes into them from here.
var pneuAct = (function () {
  'use strict';

  // The keys, as app.js names them: the undo stack, a toast in hand, and
  // when the server last queued a sync this tab asked for.
  var UNDO_KEY = 'pneu:undo';
  var FLASH_KEY = 'pneu:flash';
  var SYNC_KEY = 'pneu:phone-sync';

  // One request, its body included, ends within this.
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

  // cannot is why a row can't act, '' when it can: s is {erased,
  // vouched, checking}, heavy the row's, tooMany triage.js's words.
  function cannot(s, heavy, tooMany) {
    if (s.erased) return ERASED;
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

  function encoded(ids) { return ids.map(encodeURIComponent).join(' '); }

  // start wires it to page (shell.js show): page.els {rows, status};
  // rows() the drawn [{li, row}]; stands(row), the row still drawn with
  // the ids it had; state() for cannot; mark(m) and unmark(m); asked() and
  // ended(), each write once; ease(), a hold may have ended; checkIn().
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

    // toast is the Undo showing, {id, until}, or null.
    var toast = null, hide = 0;
    function quiet() {
      clearTimeout(hide);
      toast = null;
      page.els.status.setAttribute('class', '');
    }
    function flash(text, kind, undoable, ms) {
      if (dead) return;
      clearTimeout(hide);
      toast = undoable || null;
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
      hide = setTimeout(quiet, ms > 0 ? ms : toast ? UNDO_MS : kind === 'error' ? ERROR_MS : SAID_MS);
    }
    function undoFor(id) { return id ? { id: id, until: Date.now() + UNDO_MS } : null; }

    // takeFlash shows a toast another page left for this one. An Archive
    // all's Undo is several requests, which the shell never sends: its
    // words show without it.
    function takeFlash() {
      var v = handed(storage(function (s) {
        var x = s.getItem(FLASH_KEY);
        s.removeItem(FLASH_KEY);
        return x;
      }), Date.now());
      if (!v) return;
      var e = v.undo && tri.take(loadStack(), v.undo.id).entry;
      flash(v.text, v.kind, e && e.sweep ? null : v.undo, v.ms);
    }

    // ---- writes -------------------------------------------------------------------

    // send posts one form: {status, retry, data}, or null when no answer
    // of pneu's came.
    function send(url, body) {
      var ctl = new AbortController();
      var timer = setTimeout(function () { ctl.abort(); }, WRITE_MS);
      return fetch(url, { method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'manual',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }, body: body, signal: ctl.signal }).then(function (res) {
        var type = (res.headers.get('Content-Type') || '').split(';')[0].trim().toLowerCase();
        if (res.type !== 'basic' || res.redirected || !res.headers.get('Pneu-Instance') || type !== 'application/json') return null;
        return res.text().then(function (t) { return { status: res.status, retry: res.headers.get('Retry-After'), data: JSON.parse(t) }; });
      }).then(function (a) {
        clearTimeout(timer);
        return a;
      }, function () {
        clearTimeout(timer);
        return null;
      });
    }

    // attempt is send, and once more when the mail database was locked:
    // that wrote nothing, and is the only answer ever followed by a
    // second request.
    function attempt(url, body) {
      return send(url, body).then(function (a) {
        if (!a || a.status !== 503 || !a.data || a.data.error !== 'locked' || dead) return a;
        flash('Mail database busy, retrying…');
        return new Promise(function (resolve) { setTimeout(resolve, tri.retryAfter(a.retry)); }).then(function () {
          return dead ? a : send(url, body);
        });
      });
    }

    // The writes run one at a time, in the order asked. out counts those
    // asked for and not ended, page's the same (asked, ended): a refresh
    // that overlapped one adopts nothing. One whose turn comes after a
    // retire isn't sent.
    var chain = Promise.resolve(), out = 0;
    function enqueue(job) {
      out++;
      page.asked();
      chain = chain.then(function () { return dead ? null : job(); }).catch(function () {}).then(function () {
        out--;
        page.ended();
        if (out === 0) heard.splice(0).forEach(onView);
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
    // and ends if the server refuses it or may not have done it. what
    // names the action in a failure's words, said(resp) is a success's.
    function write(url, body, row, prev, mark, what, said) {
      enqueue(function () {
        return attempt(url, body).then(function (a) {
          if (dead) return;
          var how = outcome(a);
          if (how !== 'done') {
            if (mark) page.unmark(mark);
            flash(how === 'refused' ? what + ' failed: ' + a.data.error : tri.uncertainLine(what), 'error');
            return;
          }
          applied(a.data);
          flash(said(a.data), '', undoFor(remember(a.data, row, prev, mark)));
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

    // sheet is the open sheet: {row, li, why, open (touch.js's handle)}. What it acts on is row, as
    // drawn when it opened. One that can't act opens with the reason and
    // no items, and a new one takes its place when that changes: with the
    // items, its arming is its own, so a press already down picks nothing.
    var sheet = null;
    function openSheet(row, li) {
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
    function openOn(li) {
      if (dead) return;
      var x = page.rows().filter(function (r) { return r.li === li; })[0];
      if (x && page.stands(x.row)) openSheet(x.row, li);
    }

    function pick(act, row, li) {
      if (dead || refuses(row)) return;
      if (act === 'attention') { choose(row, li); return; }
      var args = tri.tagArgs(act, { account: row.account, threadIds: encoded(row.ids.concat(row.rest)), msgids: encoded(row.ids) }, 'row', true);
      if (args.refuse) { flash(args.refuse, 'error'); return; }
      write('/tag', tri.body(act, args), row, null, markOf(row, act), tri.verb(act), function () {
        return touch.doneText(tri.label(act), row.subject);
      });
    }

    function choose(row, li) {
      if (!row.attn) return;
      attn.open({
        kind: 'list', el: li, account: row.account, thread: row.thread, ids: encoded(row.ids), msgid: encodeURIComponent(row.msg),
        level: row.attn, by: row.by, subject: row.subject,
      }, null, {
        set: function (id, level) {
          if (dead || refuses(row)) return;
          write('/attention', attn.body(row.account, id.ids, level), row, { attn: row.attn, by: row.by },
            attn.leaves('inbox', level) ? markOf(row, 'attention') : null, 'Attention', function (resp) { return attn.doneText(resp); });
        },
        rule: function (id, p, level) {
          if (dead || refuses(row)) return;
          var b = new URLSearchParams();
          b.set('token', p.token);
          b.set('level', level);
          write('/attention/rule', b.toString(), row, null, null, 'Making the rule', function (resp) { return attn.doneText(resp, p); });
        },
        flash: flash,
        onClose: page.ease,
      });
    }

    touch.hold(page.els.rows, 'li.row', openOn);

    // ---- the stream -----------------------------------------------------------------

    // done names the writes this page applied by their place in the
    // server's view generation; heard holds the events that came while one
    // was out, whose place isn't known yet.
    var done = Object.create(null), doneOrder = [], heard = [];
    function applied(d) {
      var k = tri.appliedKey(d.epoch, d.gen);
      if (done[k]) return;
      done[k] = true;
      doneOrder.push(k);
      if (doneOrder.length > 200) delete done[doneOrder.shift()];
    }

    // onView marks the undo entries whose thread was written elsewhere
    // since, and says so when the toast's is one.
    function onView(ev) {
      if (dead) return;
      if (out > 0) { heard.push(ev); return; }
      if (done[tri.appliedKey(ev.epoch, ev.gen)]) return;
      var was = loadStack(), now = tri.undoConflicts(was, ev, null);
      if (now !== was) saveStack(now);
      if (!toast) return;
      var id = toast.id, until = toast.until;
      var turned = function (st) { var e = tri.take(st, id).entry; return !!(e && e.conflict); };
      if (!turned(now) || turned(was) || !(until > Date.now())) return;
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
      return es;
    }
    var askSync = resume.syncer({
      last: function () { return Number(storage(function (s) { return s.getItem(SYNC_KEY); })) || 0; },
      ack: function (t) { if (!dead) storage(function (s) { s.setItem(SYNC_KEY, String(t)); }); },
      post: function () {
        if (dead) return Promise.reject(new Error('retired'));
        return send('/sync', '').then(function (a) {
          if (outcome(a) !== 'done') throw new Error('not queued');
          return { queued: Array.isArray(a.data.queued) && a.data.queued.length > 0, wait: a.data.wait };
        });
      },
      later: function (f, ms) { return setTimeout(function () { if (!dead) f(); }, ms); },
      now: Date.now,
    }, SYNC_GAP);

    // stream is resume.js's, made once the page has been shown.
    var stream = null;
    return {
      holding: function () { return !!sheet || touch.active() || attn.active(); },
      // drawn: the rows on the page are new ones. Each has the button a
      // hold's sheet opens from for whoever can only click (VoiceOver, a
      // keyboard), never drawn, as the online rows do.
      drawn: function () {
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
        takeFlash();
        stream = resume.create({ open: open, close: function (es) { es.close(); }, hello: function () { page.checkIn(); }, back: askSync }, document.visibilityState !== 'visible');
        stream.start();
      },
      away: function () { if (stream) stream.pagehide(); },
      back: function () {
        if (dead || !stream) return;
        takeFlash();
        stream.pageshow(true);
      },
      retire: function () {
        dead = true;
        clearTimeout(viewTimer);
        quiet();
        if (stream && stream.current()) stream.current().close();
        attn.cancel();
        if (sheet) sheet.open.close();
        storage(function (s) { [UNDO_KEY, FLASH_KEY, SYNC_KEY].forEach(function (k) { s.removeItem(k); }); });
      },
    };
  }

  return Object.freeze({ outcome: outcome, cannot: cannot, markOf: markOf, handed: handed, start: start,
    WRITE_MS: WRITE_MS, UNDO_MS: UNDO_MS, VIEW_MS: VIEW_MS, VIEW_MOST_MS: VIEW_MOST_MS });
})();
if (typeof module === 'object' && module.exports) module.exports = pneuAct;
