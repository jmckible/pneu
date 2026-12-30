// The local inbox's copy and list (docs/phone-local.md, "The design" and
// "As built: 2b"): the snapshot's validator, the copy's store and the
// list's renderer, for shell.js, which loads after this file and alone
// decides when any of it runs. This file defines and does nothing: a
// launch the shell doesn't admit reads, draws and stores nothing.
//
// Mail reaches the page only as the snapshot's JSON, validated whole
// before anything is stored or drawn, and drawn as text into elements
// made here; icons and the mark are cloned from the document's static
// markup. A URL on the page is a row's url, checked against its row; a
// fold's href is checked against its view, and nothing draws it.
var pneuList = (function () {
  'use strict';

  // The snapshot's bounds and words, the server's (snapshot.go, read.go,
  // correct.go, attention.go); a Go test holds each to the server's.
  var MAX_BYTES = 1 << 20;
  var ROWS_MAX = 50;
  var TEXT_MAX = 300;
  var SNIP_MAX = 240;
  var MSG_BYTES = 1024;
  var IDS_MAX = 500;
  var IDS_BYTES = 16 << 10;
  var INBOX_LEVELS = ['now', 'today'];
  var DECIDERS = ['user', 'rule', 'model', 'auto', 'none'];
  var WHY_KINDS = ['', 'person', 'transactional', 'notification', 'bulk', 'noise'];
  // What a swipe left on a row does (read.go usualOf): only a sorted row
  // has a word, and one that can be acted on always has (the server has
  // none only for a row with no ids, which it sends heavy).
  var USUALS = ['', 'archive', 'trash'];
  var WHY_BY = { user: 'you', rule: 'your rule', model: 'model', auto: 'rule' };
  var SECTIONS = ['now', 'today'];
  var SECTION_NAMES = { now: ['Now', 'now'], today: ['Today', 'inbox'] };
  var FOLDS = { later: ['Later', '/later'], noise: ['Noise', '/noise'] };
  var FOLD_ORDER = ['later', 'noise'];
  var ACCOUNT = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/;
  var THREAD = /^[0-9a-f]{1,64}$/;
  var COUNT = /^[1-9][0-9]{0,2}(,[0-9]{3})*$/;
  var HEX = /^[0-9a-f]{64}$/;
  // A lone surrogate: Go writes only well-formed UTF-8, so the server
  // never sends one.
  var LONE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(^|[^\uD800-\uDBFF])[\uDC00-\uDFFF]/;
  var CONTROL = /[\u0000-\u001F\u007F-\u009F]/;
  // The widest a Date holds, in seconds either side of 1970.
  var TS_MAX = 8640000000000;

  var DOC_KEYS = ['version', 'accounts', 'failed', 'sections', 'rows', 'fold', 'more', 'unsorted'];
  var ROW_KEYS = ['account', 'thread', 'url', 'ids', 'rest', 'heavy', 'authors', 'subject', 'total', 'unread', 'flagged', 'attach',
    'ts', 'attn', 'by', 'msg', 'why', 'sec', 'snip', 'usual'];
  var WHY_KEYS = ['kind', 'by', 'mine'];
  var FOLD_KEYS = ['view', 'name', 'authors', 'count', 'more', 'unread', 'href'];
  var RECORD_KEYS = ['text', 'proved', 'sum'];

  // The copy lives 7 days from the check-in that last proved it, and a
  // copy dated more than 5 minutes ahead of the phone's clock is erased.
  var KEEP_MS = 7 * 24 * 3600 * 1000;
  var AHEAD_MS = 5 * 60 * 1000;
  // Each store operation, the open included, and the digest end within
  // this; past it the operation is abandoned and its late completion
  // ignored.
  var STORE_MS = 5000;

  function plain(o) {
    return o !== null && typeof o === 'object' && !Array.isArray(o) && Object.getPrototypeOf(o) === Object.prototype;
  }

  function exactly(o, keys) {
    var got = Object.keys(o);
    return got.length === keys.length && keys.every(function (k) { return Object.prototype.hasOwnProperty.call(o, k); });
  }

  function bool(v) { return v === true || v === false; }

  function safe(v, min) { return typeof v === 'number' && Number.isSafeInteger(v) && v >= min; }

  function has(o, k) { return Object.prototype.hasOwnProperty.call(o, k); }

  // Text is bounded in code points and ids in UTF-8 bytes, as the server
  // bounds them.
  function points(s) {
    var n = 0;
    for (var i = 0; i < s.length; i++) {
      var c = s.charCodeAt(i);
      if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length) {
        var d = s.charCodeAt(i + 1);
        if (d >= 0xdc00 && d <= 0xdfff) i++;
      }
      n++;
    }
    return n;
  }

  function bytes(s) { return new TextEncoder().encode(s).length; }

  function str(v) { return typeof v === 'string' && !LONE.test(v); }

  function text(v, max) { return str(v) && points(v) <= max; }

  // ids are a row's message ids as the shell may act on them: each a
  // string that names something, none twice across ids and rest.
  function ids(v) {
    return Array.isArray(v) && v.every(function (s) { return str(s) && s !== '' && !CONTROL.test(s); });
  }

  function validWhy(w, by) {
    return plain(w) && exactly(w, WHY_KEYS) && typeof w.kind === 'string' && WHY_KINDS.indexOf(w.kind) >= 0 &&
      w.by === WHY_BY[by] && w.mine === (by === 'rule');
  }

  // validRow checks the row's fields and the relationships Go keeps
  // between them (snapshot.go snapRowOf, read.go listData, correct.go
  // attnBy): a check of the producer's rules, not a second producer.
  function validRow(r, doc) {
    if (!plain(r) || !exactly(r, ROW_KEYS)) return false;
    if (!str(r.account) || doc.accounts.indexOf(r.account) < 0 || doc.failed.indexOf(r.account) >= 0) return false;
    if (typeof r.thread !== 'string' || !THREAD.test(r.thread)) return false;
    if (r.url !== '/t/' + encodeURIComponent(r.account) + '/' + encodeURIComponent(r.thread)) return false;
    if (!ids(r.ids) || !ids(r.rest) || !bool(r.heavy)) return false;
    if (r.heavy) {
      if (r.ids.length !== 0 || r.rest.length !== 0) return false;
    } else {
      var all = r.ids.concat(r.rest);
      if (r.ids.length === 0 || all.length > IDS_MAX || !unique(all)) return false;
      var n = 0;
      for (var i = 0; i < all.length; i++) n += bytes(all[i]);
      if (n > IDS_BYTES) return false;
    }
    if (!text(r.authors, TEXT_MAX) || !text(r.subject, TEXT_MAX) || !text(r.snip, SNIP_MAX)) return false;
    if (!safe(r.total, 1) || !bool(r.unread) || !bool(r.flagged) || !bool(r.attach)) return false;
    if (!safe(r.ts, -TS_MAX) || r.ts > TS_MAX) return false;
    if (!str(r.attn) || !str(r.by) || !str(r.msg) || !str(r.sec)) return false;
    if (typeof r.usual !== 'string' || USUALS.indexOf(r.usual) < 0) return false;
    if (r.attn === '') {
      if (r.by !== '' || r.msg !== '' || r.why !== null || r.usual !== '') return false;
    } else {
      // Only a sectioned Inbox is sorted, and it holds Now and Today.
      if (!doc.sections || INBOX_LEVELS.indexOf(r.attn) < 0 || DECIDERS.indexOf(r.by) < 0 || bytes(r.msg) > MSG_BYTES) return false;
      if (!r.heavy && r.ids.indexOf(r.msg) < 0) return false;
      if (!r.heavy && r.usual === '') return false;
      if (r.by === 'none' ? r.why !== null : !validWhy(r.why, r.by)) return false;
    }
    if (!doc.sections) return r.sec === '';
    return r.sec === (r.attn === 'now' ? 'now' : 'today');
  }

  function validFold(f) {
    if (!plain(f) || !exactly(f, FOLD_KEYS) || typeof f.view !== 'string' || !has(FOLDS, f.view)) return false;
    var want = FOLDS[f.view];
    return f.name === want[0] && f.href === want[1] && text(f.authors, TEXT_MAX) && typeof f.count === 'string' && COUNT.test(f.count) && bool(f.more) && bool(f.unread);
  }

  function unique(a) { return a.every(function (v, i) { return a.indexOf(v) === i; }); }

  // snapshot is the snapshot in text, the body exactly as the server sent
  // it, parsed and checked whole; null if any field breaks a rule.
  function snapshot(t) {
    if (typeof t !== 'string' || bytes(t) > MAX_BYTES) return null;
    var o;
    try { o = JSON.parse(t); } catch (e) { return null; }
    if (!plain(o) || !exactly(o, DOC_KEYS) || o.version !== 1) return null;
    if (!Array.isArray(o.accounts) || !unique(o.accounts) || !o.accounts.every(function (a) { return typeof a === 'string' && ACCOUNT.test(a); })) return null;
    if (!Array.isArray(o.failed) || !unique(o.failed) || !o.failed.every(function (a) { return o.accounts.indexOf(a) >= 0; })) return null;
    if (!bool(o.sections) || !bool(o.more) || !safe(o.unsorted, 0)) return null;
    if (!Array.isArray(o.rows) || o.rows.length > ROWS_MAX || !o.rows.every(function (r) { return validRow(r, o); })) return null;
    if (!unique(o.rows.map(function (r) { return r.account + '/' + r.thread; }))) return null;
    if (!Array.isArray(o.fold) || !o.fold.every(validFold)) return null;
    // Later and Noise fold only under a sectioned Inbox, in that order.
    var order = o.fold.map(function (f) { return FOLD_ORDER.indexOf(f.view); });
    if ((!o.sections && o.fold.length > 0) || !order.every(function (n, i) { return i === 0 || n > order[i - 1]; })) return null;
    return o;
  }

  // record is the copy's record as stored, when it has the copy's shape:
  // {text, proved, sum}, nothing else.
  function record(v) {
    return plain(v) && exactly(v, RECORD_KEYS) && typeof v.text === 'string' && safe(v.proved, 0) && typeof v.sum === 'string' && HEX.test(v.sum) ? v : null;
  }

  // sameRecord: the store holds now (cur) what was read before (was):
  // the same bytes with the same proof and sum, or no copy for none, or
  // for a value that isn't a copy's record, still none that is.
  function sameRecord(cur, was) {
    var a = record(cur), b = record(was);
    if (a || b) return !!a && !!b && a.text === b.text && a.proved === b.proved && a.sum === b.sum;
    return (cur === undefined) === (was === undefined);
  }

  // fresh: a copy proved at proved (ms) may still be kept at now.
  function fresh(proved, now) {
    return now - proved <= KEEP_MS && proved - now <= AHEAD_MS;
  }

  function hex(buf) {
    return Array.prototype.map.call(new Uint8Array(buf), function (b) { return (b < 16 ? '0' : '') + b.toString(16); }).join('');
  }

  // bounded is p, or a failure once ms have passed without it.
  function bounded(p, ms) {
    return new Promise(function (resolve, reject) {
      var timer = setTimeout(function () { reject(new Error('timed out')); }, ms);
      p.then(function (v) { clearTimeout(timer); resolve(v); }, function (e) { clearTimeout(timer); reject(e); });
    });
  }

  // digest is the lowercase hex SHA-256 of t as UTF-8, as the check-in
  // hashes the snapshot's bytes; local work, bounded as a store
  // operation is.
  function digest(t) {
    return bounded(Promise.resolve().then(function () { return crypto.subtle.digest('SHA-256', new TextEncoder().encode(t)); }), STORE_MS).then(hex);
  }

  // judge is a stored record as the shell may use it, at now: {copy:
  // {text, doc, sum, proved}} for a whole, complete, fresh snapshot whose
  // sum is its text's; {bad: true} for anything else stored; {} for none.
  function judge(v, now) {
    if (v === undefined) return Promise.resolve({});
    var r = record(v);
    if (!r || !fresh(r.proved, now)) return Promise.resolve({ bad: true });
    var doc = snapshot(r.text);
    if (!doc || doc.failed.length !== 0) return Promise.resolve({ bad: true });
    return digest(r.text).then(function (sum) {
      return sum === r.sum ? { copy: { text: r.text, doc: doc, sum: sum, proved: r.proved } } : { bad: true };
    });
  }

  // ---- dates and words --------------------------------------------------------

  var MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

  function two(n) { return (n < 10 ? '0' : '') + n; }

  // shortDate is read.go's shortDate in the phone's zone: the time today,
  // the month and day this year, the numeric date before.
  function shortDate(ts, now) {
    var t = new Date(ts * 1000), n = new Date(now);
    if (t.getFullYear() === n.getFullYear()) {
      if (t.getMonth() === n.getMonth() && t.getDate() === n.getDate()) {
        return (t.getHours() % 12 || 12) + ':' + two(t.getMinutes()) + ' ' + (t.getHours() < 12 ? 'AM' : 'PM');
      }
      return MONTHS[t.getMonth()] + ' ' + t.getDate();
    }
    return (t.getMonth() + 1) + '/' + t.getDate() + '/' + two(((t.getFullYear() % 100) + 100) % 100);
  }

  // ago is triage.js's, in whole words.
  function ago(at, now) {
    var tri = typeof module === 'object' && module.exports ? require('./triage.js') : window.Pneu.triage;
    return tri.ago(now - at, true);
  }

  var WHY_NOT = { offline: ' · no connection', failed: " · couldn't check" };
  // How long rows proved and saved, with nothing wrong, go without a word:
  // the line is for news, and "Loaded just now" isn't.
  var QUIET = 5 * 60000;

  // Loaded, never Updated: that is the online pages' word for Gmail's last
  // sync, and these rows can be the server's to the letter while its sync
  // is hours behind.
  // syncLine is what the line under the title says: what the latest
  // check-in found, and when the rows shown were last proved. s: copy
  // (none; proved, by the latest check-in or fetched since; stored, held
  // on the phone and not proved; memory, rows held for this load alone),
  // at (when the rows were last proved, ms), stored (the store holds the
  // rows), saved (it holds that proof too), status (checking, offline,
  // failed or ok), behind (the check's answer named other rows than these,
  // which are being fetched), erase (null, erasing, erased or failed), mail (the
  // accounts a Sync asked for is still checking, none named yet, or null),
  // none (a Sync's answer was the list as it was: shell-act.js look).
  // Rows proved within QUIET, saved, with no connection or check missing,
  // say nothing (''), and so do stored ones proved within it while the
  // check hasn't answered: a line its answer would take back isn't said.
  // Once it has named other rows (behind), the line says these are saved.
  function syncLine(s, now) {
    var why = WHY_NOT[s.status] || '';
    if (s.erase === 'erasing') return "Erasing this phone's copy…";
    if (s.mail && s.status !== 'offline') return 'Checking ' + (s.mail.length ? s.mail.join(', ') + ' ' : '') + 'for mail…';
    if (s.none && !why && !s.erase) return 'No new mail';
    if (s.copy === 'none') {
      if (s.erase === 'erased') return 'Nothing is saved on this phone.';
      if (s.status === 'checking') return 'Nothing is saved on this phone yet. It needs a connection.';
      if (s.status === 'offline') return 'Nothing is saved on this phone, and there is no connection.';
      return 'Nothing is saved on this phone yet' + (why || '.');
    }
    if (s.copy === 'proved' && s.saved && !why && now - s.at < QUIET) return '';
    if (s.copy === 'proved') return 'Loaded ' + ago(s.at, now) + (s.saved ? '' : s.stored ? " · couldn't save" : ' · not saved on this phone') + why;
    if (s.copy === 'memory') return 'Not saved on this phone' + why;
    var saved = 'saved copy from ' + shortDate(Math.floor(s.at / 1000), now);
    if (s.status === 'checking') return !s.behind && now - s.at < QUIET ? '' : 'Checking · ' + saved;
    return 'S' + saved.slice(1) + why;
  }

  // ---- the store ----------------------------------------------------------------

  // The copy's database, pneu-local, store meta: copy (the record), erase
  // (the erase generation, 0 when absent) and reset (the mark 1c records).
  // Only ever opened, read and written in transactions, never deleted.
  function open() {
    return new Promise(function (resolve, reject) {
      var done = false;
      var req = indexedDB.open('pneu-local', 1);
      req.onupgradeneeded = function () { req.result.createObjectStore('meta'); };
      req.onsuccess = function () {
        var db = req.result;
        if (done) { db.close(); return; }
        done = true;
        db.onversionchange = function () { db.close(); };
        resolve(db);
      };
      req.onerror = function () { done = true; reject(req.error); };
      req.onblocked = function () { done = true; reject(new Error('blocked')); };
    });
  }

  // writes are the refresh's writes not yet ended, each as its {abort},
  // from before its database is open, which abortWrites ends.
  var writes = [];

  // within runs f(store, out) in one transaction of mode, resolving with
  // out.value once the transaction is complete, or failing once it fails,
  // aborts or takes longer than STORE_MS from the open (then aborted, and
  // its late completion ignored). f's later requests are made from its
  // earlier ones' success, inside the same transaction. A tracked one is
  // what abortWrites ends.
  function within(mode, f, tracked) {
    return new Promise(function (resolve, reject) {
      var tx = null, db = null, over = false;
      var mine = { abort: function () {
        if (!tx) { end(false, new Error('aborted')); return; }
        try { tx.abort(); } catch (e) { /* it ended meanwhile */ }
      } };
      if (tracked) writes.push(mine);
      function end(ok, v) {
        if (over) return;
        over = true;
        clearTimeout(timer);
        var i = writes.indexOf(mine);
        if (i >= 0) writes.splice(i, 1);
        if (db) db.close();
        if (ok) resolve(v);
        else reject(v);
      }
      var timer = setTimeout(function () {
        if (tx) {
          try { tx.abort(); } catch (e) { /* it ended meanwhile */ }
        }
        end(false, new Error('the store took too long'));
      }, STORE_MS);
      open().then(function (d) {
        if (over) { d.close(); return; }
        db = d;
        var out = { value: undefined };
        try {
          tx = d.transaction('meta', mode);
          tx.oncomplete = function () { end(true, out.value); };
          tx.onerror = tx.onabort = function () { end(false, tx.error || new Error('aborted')); };
          f(tx.objectStore('meta'), out);
        } catch (e) {
          if (tx) {
            try { tx.abort(); } catch (x) { /* it ended meanwhile */ }
          }
          end(false, e);
        }
      }, function (e) { end(false, e); });
    });
  }

  // abortWrites ends every refresh write still open, its transaction made
  // or not: before an erase issues its own, and when a write to the mail
  // is asked for, which the bytes going in may lack. One already
  // committing lands; an erase after it takes it away.
  function abortWrites() {
    writes.slice().forEach(function (w) { w.abort(); });
  }

  function gen(v) { return safe(v, 0) ? v : 0; }

  // read is {copy: the value stored, erase: the generation}, in one
  // transaction.
  function read() {
    return within('readonly', function (st, out) {
      var c = st.get('copy'), e = st.get('erase');
      e.onsuccess = function () { out.value = { copy: c.result, erase: gen(e.result) }; };
    });
  }

  // generation is the erase generation now.
  function generation() {
    return within('readonly', function (st, out) {
      var e = st.get('erase');
      e.onsuccess = function () { out.value = gen(e.result); };
    });
  }

  function mark() {
    return within('readonly', function (st, out) {
      var g = st.get('reset');
      g.onsuccess = function () { out.value = g.result; };
    });
  }

  // when runs f(st, copy) inside one readwrite transaction only while the
  // generation is still at: 'done', 'erased' (the generation moved) or
  // 'changed' (f found the copy changed and wrote nothing).
  function when(at, f) {
    return within('readwrite', function (st, out) {
      var c = st.get('copy'), e = st.get('erase');
      e.onsuccess = function () {
        if (gen(e.result) !== at) out.value = 'erased';
        else out.value = f(st, c.result) === false ? 'changed' : 'done';
      };
    }, true);
  }

  // recordMark records the reset mark, only while the generation is at:
  // true if recorded.
  function recordMark(m, at) {
    return when(at, function (st) { st.put(m, 'reset'); }).then(function (how) { return how === 'done'; });
  }

  function forgetMark() {
    return within('readwrite', function (st) { st.delete('reset'); });
  }

  // store writes rec as the copy, only while the generation is at and the
  // store holds what the refresh read at its start (was): 'stored',
  // 'erased' or 'changed'. Which write came last decides, never the
  // phone's clock.
  function store(rec, at, was) {
    return when(at, function (st, cur) {
      if (!sameRecord(cur, was)) return false;
      st.put({ text: rec.text, proved: rec.proved, sum: rec.sum }, 'copy');
    }).then(function (how) { return how === 'done' ? 'stored' : how; });
  }

  // renew writes proved for the copy the refresh read and hashed (was),
  // only while the generation is at and the store still holds that very
  // record: true if renewed.
  function renew(was, proved, at) {
    return when(at, function (st, cur) {
      if (!sameRecord(cur, was)) return false;
      st.put({ text: was.text, proved: proved, sum: was.sum }, 'copy');
    }).then(function (how) { return how === 'done'; });
  }

  // eraseAll is the erase: the copy deleted and the generation advanced,
  // in one transaction.
  function eraseAll() {
    return within('readwrite', function (st) {
      var e = st.get('erase');
      e.onsuccess = function () {
        st.delete('copy');
        st.put(gen(e.result) + 1, 'erase');
      };
    });
  }

  // eraseIf erases as eraseAll does, only while the generation is at and
  // the store holds the record examined (sameRecord): a copy another
  // window stored or renewed since isn't erased for the one that was
  // found wanting. True if erased.
  function eraseIf(examined, at) {
    return within('readwrite', function (st, out) {
      var c = st.get('copy'), e = st.get('erase');
      e.onsuccess = function () {
        out.value = c.result !== undefined && gen(e.result) === at && sameRecord(c.result, examined);
        if (!out.value) return;
        st.delete('copy');
        st.put(gen(e.result) + 1, 'erase');
      };
    });
  }

  // ---- the list -------------------------------------------------------------------

  // icon is a clone of the document's static icon by name, one of the
  // fixed names below; never one built here.
  function icon(name) {
    var kids = document.getElementById('icons').content.children;
    for (var i = 0; i < kids.length; i++) {
      if (kids[i].getAttribute('data-ico') === name) return kids[i].cloneNode(true);
    }
    return null;
  }

  function el(tag, cls, t) {
    var e = document.createElement(tag);
    if (cls) e.setAttribute('class', cls);
    if (t !== undefined) e.textContent = t;
    return e;
  }

  function add(parent, child) {
    if (child) parent.appendChild(child);
    return child;
  }

  function sectionItem(sec) {
    var li = el('li', 'sec');
    li.setAttribute('data-sec', sec);
    add(li, icon(SECTION_NAMES[sec][1]));
    add(li, el('span', 'nm', SECTION_NAMES[sec][0]));
    return li;
  }

  function rowItem(r, now) {
    var li = el('li', 'row' + (r.unread ? ' unread' : '') + (r.flagged ? ' flagged' : '') + (r.attach ? ' attach' : ''));
    if (r.attn !== '') li.setAttribute('data-attn', r.attn);
    if (r.sec !== '') li.setAttribute('data-sec', r.sec);
    var a = add(li, el('a', 'face'));
    a.setAttribute('href', r.url);
    add(a, el('span', 'authors', r.authors));
    if (r.total > 1) add(a, el('span', 'count', String(r.total)));
    var date = add(a, el('span', 'date'));
    if (r.attach) add(date, icon('attach'));
    var time = add(date, el('time', null, shortDate(r.ts, now)));
    time.setAttribute('datetime', new Date(r.ts * 1000).toISOString());
    var subject = add(a, el('span', 'subject'));
    if (r.flagged) add(subject, icon('starred'));
    add(subject, el('span', null, r.subject));
    if (r.snip !== '') add(a, el('span', 'snip', r.snip));
    if (r.sec === 'now' && r.why) add(a, el('span', 'why' + (r.why.mine ? ' mine' : ''), (r.why.kind ? r.why.kind + ' · ' : '') + r.why.by));
    return li;
  }

  // later is Later's count from doc's fold, as the controls say it
  // (docs/inbox.md, 6 "The phone"): {n, more, unread}, n 0 when Later
  // holds nothing; null with no doc or no sections, where there is no Later. Of
  // the fold only Later's count and unread and the entries' more are read: nothing
  // draws its authors. Every entry's more is the inbox's, past the
  // snapshot's bound, so with no Later entry Noise's more still says
  // Later may hold some (0+, as the online pages say).
  function later(doc) {
    if (!doc || !doc.sections) return null;
    var f = doc.fold.filter(function (x) { return x.view === 'later'; })[0];
    return f ? { n: Number(f.count.replace(/,/g, '')), more: f.more, unread: f.unread } : { n: 0, more: doc.fold.some(function (x) { return x.more; }), unread: false };
  }

  // laterItems is the views sheet's Later count, words for whoever can't
  // see it and the number, for its .ct; none for none.
  // tail, for words alone, says some of it is unread.
  function laterItems(full, tail) {
    return full ? [el('span', 'sr-only', ', threads '), el('span', null, full)].concat(tail ? [el('span', 'sr-only', tail)] : []) : [];
  }

  // put is o with k set to v, o unchanged.
  function put(o, k, v) {
    var out = {};
    Object.keys(o).forEach(function (n) { out[n] = o[n]; });
    out[k] = v;
    return out;
  }

  // marked is doc with marks applied in order, what writes not yet in the
  // server's bytes do to its rows (shell.js marks): {account, thread,
  // gone: true} takes the row away, {account, thread, flag, on} sets its
  // unread or its flagged. doc itself is never changed.
  function marked(doc, marks) {
    if (!doc || marks.length === 0) return doc;
    return put(doc, 'rows', marks.reduce(function (rows, m) {
      var is = function (r) { return r.account === m.account && r.thread === m.thread; };
      if (m.gone) return rows.filter(function (r) { return !is(r); });
      return rows.map(function (r) { return is(r) ? put(r, m.flag, m.on) : r; });
    }, doc.rows));
  }

  // render builds doc's rows off the document: {rows, of}, rows a list of
  // elements for the list and of the row each of them is, null for a
  // section's header; with doc null, none. It throws, having put nothing
  // on the page, if any of it won't build.
  function render(doc, now) {
    var out = { rows: [], of: [] };
    if (!doc) return out;
    var sec = '';
    doc.rows.forEach(function (r) {
      if (doc.sections && r.sec !== sec) {
        sec = r.sec;
        out.rows.push(sectionItem(sec));
        out.of.push(null);
      }
      out.rows.push(rowItem(r, now));
      out.of.push(r);
    });
    return out;
  }

  // dates sets every drawn row's date again from its row, as now reads it.
  function dates(rows, doc, now) {
    if (!doc) return;
    var times = [];
    (function walk(n) {
      for (var i = 0; i < n.children.length; i++) {
        var c = n.children[i];
        if (c.tagName === 'TIME') times.push(c);
        else walk(c);
      }
    })(rows);
    var i = 0;
    doc.rows.forEach(function (r) { if (times[i]) times[i++].textContent = shortDate(r.ts, now); });
  }

  return Object.freeze({
    MAX_BYTES: MAX_BYTES, KEEP_MS: KEEP_MS, AHEAD_MS: AHEAD_MS, STORE_MS: STORE_MS,
    snapshot: snapshot, record: record, sameRecord: sameRecord, fresh: fresh, digest: digest, judge: judge, shortDate: shortDate, ago: ago,
    syncLine: syncLine, read: read, generation: generation, mark: mark, recordMark: recordMark, forgetMark: forgetMark, store: store,
    renew: renew, eraseAll: eraseAll, eraseIf: eraseIf, abortWrites: abortWrites, marked: marked, render: render, dates: dates,
    later: later, laterItems: laterItems,
  });
})();
if (typeof module === 'object' && module.exports) module.exports = pneuList;
