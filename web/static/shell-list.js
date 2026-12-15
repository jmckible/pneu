// The local inbox's copy and list (docs/phone-local.md, "The design" and
// "As built: 2b"): the snapshot's validator, the copy's store and the
// list's renderer, for shell.js, which loads after this file and alone
// decides when any of it runs. This file defines and does nothing: a
// launch the shell doesn't admit reads, draws and stores nothing.
//
// Mail reaches the page only as the snapshot's JSON, validated whole
// before anything is stored or drawn, and drawn as text into elements
// made here; icons and the mark are cloned from the document's static
// markup. A URL on the page is a row's url or a fold's href, each
// checked against its row or its view.
var pneuList = (function () {
  'use strict';

  // The snapshot's bounds and words, the server's (snapshot.go, read.go,
  // correct.go, attention); a Go test holds each list to the server's.
  var MAX_BYTES = 1 << 20;
  var ROWS_MAX = 50;
  var TEXT_MAX = 300;
  var SNIP_MAX = 240;
  var MSG_BYTES = 1024;
  var IDS_MAX = 500;
  var IDS_BYTES = 16 << 10;
  var LEVELS = ['now', 'today', 'later', 'never'];
  var DECIDERS = ['user', 'rule', 'model', 'auto', 'none'];
  var WHY_KINDS = ['', 'person', 'transactional', 'notification', 'bulk', 'noise'];
  var WHY_BY = ['you', 'your rule', 'model', 'rule'];
  var SECTIONS = ['now', 'today'];
  var FOLDS = { later: ['Later', '/later'], noise: ['Noise', '/noise'] };
  var ACCOUNT = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/;
  var THREAD = /^[0-9a-f]{1,64}$/;
  var COUNT = /^[0-9]{1,3}(,[0-9]{3})*$/;
  var HEX = /^[0-9a-f]{64}$/;

  var DOC_KEYS = ['version', 'accounts', 'failed', 'sections', 'rows', 'fold', 'more', 'unsorted'];
  var ROW_KEYS = ['account', 'thread', 'url', 'ids', 'rest', 'heavy', 'authors', 'subject', 'total', 'unread', 'flagged', 'attach',
    'ts', 'attn', 'by', 'msg', 'why', 'sec', 'snip'];
  var WHY_KEYS = ['kind', 'by', 'mine'];
  var FOLD_KEYS = ['view', 'name', 'authors', 'count', 'more', 'href'];
  var RECORD_KEYS = ['text', 'proved', 'sum'];

  // The copy lives 7 days from the check-in that last proved it, and a
  // copy dated more than 5 minutes ahead of the phone's clock is erased.
  var KEEP_MS = 7 * 24 * 3600 * 1000;
  var AHEAD_MS = 5 * 60 * 1000;

  function plain(o) {
    return o !== null && typeof o === 'object' && !Array.isArray(o) && Object.getPrototypeOf(o) === Object.prototype;
  }

  function exactly(o, keys) {
    var got = Object.keys(o);
    return got.length === keys.length && keys.every(function (k) { return Object.prototype.hasOwnProperty.call(o, k); });
  }

  function bool(v) { return v === true || v === false; }

  function safe(v, min) { return typeof v === 'number' && Number.isSafeInteger(v) && v >= min; }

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

  function text(v, max) { return typeof v === 'string' && points(v) <= max; }

  function strings(v) { return Array.isArray(v) && v.every(function (s) { return typeof s === 'string'; }); }

  function validWhy(w) {
    return plain(w) && exactly(w, WHY_KEYS) && typeof w.kind === 'string' && WHY_KINDS.indexOf(w.kind) >= 0 &&
      typeof w.by === 'string' && WHY_BY.indexOf(w.by) >= 0 && bool(w.mine);
  }

  function validRow(r, doc) {
    if (!plain(r) || !exactly(r, ROW_KEYS)) return false;
    if (typeof r.account !== 'string' || doc.accounts.indexOf(r.account) < 0 || doc.failed.indexOf(r.account) >= 0) return false;
    if (typeof r.thread !== 'string' || !THREAD.test(r.thread)) return false;
    if (r.url !== '/t/' + encodeURIComponent(r.account) + '/' + encodeURIComponent(r.thread)) return false;
    if (!strings(r.ids) || !strings(r.rest) || !bool(r.heavy)) return false;
    if (r.heavy) {
      if (r.ids.length !== 0 || r.rest.length !== 0) return false;
    } else if (r.ids.length + r.rest.length > IDS_MAX || bytes(r.ids.concat(r.rest).join('')) > IDS_BYTES) {
      return false;
    }
    if (!text(r.authors, TEXT_MAX) || !text(r.subject, TEXT_MAX) || !text(r.snip, SNIP_MAX)) return false;
    if (!safe(r.total, 0) || !bool(r.unread) || !bool(r.flagged) || !bool(r.attach)) return false;
    if (!safe(r.ts, -Number.MAX_SAFE_INTEGER)) return false;
    if (typeof r.attn !== 'string' || typeof r.by !== 'string' || typeof r.msg !== 'string') return false;
    if (r.attn === '') {
      if (r.by !== '' || r.msg !== '' || r.why !== null) return false;
    } else {
      if (LEVELS.indexOf(r.attn) < 0 || DECIDERS.indexOf(r.by) < 0 || bytes(r.msg) > MSG_BYTES) return false;
      if (!r.heavy && r.ids.indexOf(r.msg) < 0) return false;
      if (r.why !== null && !validWhy(r.why)) return false;
    }
    if (typeof r.sec !== 'string') return false;
    return doc.sections ? SECTIONS.indexOf(r.sec) >= 0 : r.sec === '';
  }

  function validFold(f) {
    if (!plain(f) || !exactly(f, FOLD_KEYS) || typeof f.view !== 'string' || !Object.prototype.hasOwnProperty.call(FOLDS, f.view)) return false;
    var want = FOLDS[f.view];
    return f.name === want[0] && f.href === want[1] && text(f.authors, TEXT_MAX) && typeof f.count === 'string' && COUNT.test(f.count) && bool(f.more);
  }

  function unique(a) { return a.every(function (v, i) { return a.indexOf(v) === i; }); }

  // snapshot is the snapshot in text, the body exactly as the server sent
  // it, parsed and checked whole; null if any field breaks a rule.
  function snapshot(t) {
    if (typeof t !== 'string' || bytes(t) > MAX_BYTES) return null;
    var o;
    try { o = JSON.parse(t); } catch (e) { return null; }
    if (!plain(o) || !exactly(o, DOC_KEYS) || o.version !== 1) return null;
    if (!strings(o.accounts) || !unique(o.accounts) || !o.accounts.every(function (a) { return ACCOUNT.test(a); })) return null;
    if (!strings(o.failed) || !unique(o.failed) || !o.failed.every(function (a) { return o.accounts.indexOf(a) >= 0; })) return null;
    if (!bool(o.sections) || !bool(o.more) || !safe(o.unsorted, 0)) return null;
    if (!Array.isArray(o.rows) || o.rows.length > ROWS_MAX || !o.rows.every(function (r) { return validRow(r, o); })) return null;
    if (!Array.isArray(o.fold) || !o.fold.every(validFold) || !unique(o.fold.map(function (f) { return f.view; }))) return null;
    return o;
  }

  // record is the copy's record as stored, when it has the copy's shape:
  // {text, proved, sum}, nothing else.
  function record(v) {
    return plain(v) && exactly(v, RECORD_KEYS) && typeof v.text === 'string' && safe(v.proved, 0) && typeof v.sum === 'string' && HEX.test(v.sum) ? v : null;
  }

  // fresh: a copy proved at proved (ms) may still be kept at now.
  function fresh(proved, now) {
    return now - proved <= KEEP_MS && proved - now <= AHEAD_MS;
  }

  function hex(buf) {
    return Array.prototype.map.call(new Uint8Array(buf), function (b) { return (b < 16 ? '0' : '') + b.toString(16); }).join('');
  }

  // digest is the lowercase hex SHA-256 of t as UTF-8, as the check-in
  // hashes the snapshot's bytes.
  function digest(t) {
    return crypto.subtle.digest('SHA-256', new TextEncoder().encode(t)).then(hex);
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

  function ago(at, now) {
    var m = Math.floor((now - at) / 60000);
    if (m < 1) return 'just now';
    if (m < 60) return m + (m === 1 ? ' minute ago' : ' minutes ago');
    var h = Math.floor(m / 60);
    if (h < 24) return h + (h === 1 ? ' hour ago' : ' hours ago');
    return shortDate(Math.floor(at / 1000), now);
  }

  // syncLine is what the line under the title says. s: copy (none,
  // stored, proved or memory: rows drawn for this load alone), at (when
  // the copy was last proved, ms), status (checking, offline, failed or
  // ok: what the latest check-in found), unsaved, erased.
  function syncLine(s, now) {
    if (s.erased) return 'Nothing is saved on this phone.';
    if (s.copy === 'none') {
      if (s.status === 'checking') return 'Nothing is saved on this phone yet. It needs a connection.';
      if (s.status === 'offline') return 'Nothing is saved on this phone, and there is no connection.';
      if (s.status === 'failed') return "Nothing is saved on this phone yet · couldn't check";
      return 'Nothing is saved on this phone yet.';
    }
    if (s.copy === 'proved') return 'Updated ' + ago(s.at, now) + (s.unsaved ? ' · not saved on this phone' : '');
    if (s.copy === 'memory') return 'Not saved on this phone';
    var saved = 'saved copy from ' + shortDate(Math.floor(s.at / 1000), now);
    if (s.status === 'checking') return 'Checking · ' + saved;
    var line = 'S' + saved.slice(1);
    if (s.status === 'offline') return line + ' · no connection';
    if (s.status === 'failed') return line + " · couldn't check";
    return line;
  }

  // ---- the store ----------------------------------------------------------------

  // The copy's database, pneu-local, store meta: copy (the record), erase
  // (the erase generation, 0 when absent) and reset (the mark 1c records).
  // Only ever opened, read and written in transactions, never deleted.
  function open() {
    return new Promise(function (resolve, reject) {
      var req = indexedDB.open('pneu-local', 1);
      req.onupgradeneeded = function () { req.result.createObjectStore('meta'); };
      req.onsuccess = function () {
        var db = req.result;
        db.onversionchange = function () { db.close(); };
        resolve(db);
      };
      req.onerror = function () { reject(req.error); };
      req.onblocked = function () { reject(new Error('blocked')); };
    });
  }

  // within runs f(store, out) in one transaction of mode, resolving with
  // out.value once the transaction is complete. f's later requests are
  // made from its earlier ones' success, inside the same transaction.
  function within(mode, f) {
    return open().then(function (db) {
      return new Promise(function (resolve, reject) {
        var tx, out = { value: undefined };
        try {
          tx = db.transaction('meta', mode);
          f(tx.objectStore('meta'), out);
        } catch (e) {
          db.close();
          reject(e);
          return;
        }
        tx.oncomplete = function () { db.close(); resolve(out.value); };
        tx.onerror = tx.onabort = function () { db.close(); reject(tx.error || new Error('aborted')); };
      });
    });
  }

  function gen(v) { return safe(v, 0) ? v : 0; }

  function sumOf(v) { return plain(v) && typeof v.sum === 'string' ? v.sum : null; }

  // read is {copy: the record as stored, erase: the generation}, in one
  // transaction.
  function read() {
    return within('readonly', function (st, out) {
      var c = st.get('copy'), e = st.get('erase');
      e.onsuccess = function () { out.value = { copy: c.result, erase: gen(e.result) }; };
    });
  }

  function mark() {
    return within('readonly', function (st, out) {
      var g = st.get('reset');
      g.onsuccess = function () { out.value = g.result; };
    });
  }

  // when runs f(st, copy) inside one readwrite transaction only while the
  // generation is still at: true if it ran.
  function when(at, f) {
    return within('readwrite', function (st, out) {
      var c = st.get('copy'), e = st.get('erase');
      e.onsuccess = function () {
        out.value = gen(e.result) === at && f(st, c.result) !== false;
      };
    });
  }

  // recordMark records the reset mark, only while the generation is at.
  function recordMark(m, at) {
    return when(at, function (st) { st.put(m, 'reset'); });
  }

  function forgetMark() {
    return within('readwrite', function (st) { st.delete('reset'); });
  }

  // store writes rec as the copy, only while the generation is at, and
  // not over a copy another window proved after since (ms): 'stored',
  // 'erased' (the generation moved) or 'newer'.
  function store(rec, at, since) {
    var why = 'erased';
    return when(at, function (st, cur) {
      var r = record(cur);
      if (r && r.sum !== rec.sum && r.proved > since) { why = 'newer'; return false; }
      st.put({ text: rec.text, proved: rec.proved, sum: rec.sum }, 'copy');
    }).then(function (ok) { return ok ? 'stored' : why; });
  }

  // renew writes proved for the copy whose sum is sum, the record that
  // was hashed, only while the generation is at and the store still holds
  // it: true if renewed.
  function renew(copy, proved, at) {
    return when(at, function (st, cur) {
      if (sumOf(cur) !== copy.sum) return false;
      st.put({ text: copy.text, proved: proved, sum: copy.sum }, 'copy');
    });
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

  // eraseIf erases as eraseAll does, only while the store holds the record
  // examined (by its sum, or no sum for both): a copy another window
  // stored since isn't erased for the one that was found wanting.
  function eraseIf(examined) {
    return within('readwrite', function (st, out) {
      var c = st.get('copy'), e = st.get('erase');
      e.onsuccess = function () {
        out.value = c.result !== undefined && sumOf(c.result) === sumOf(examined);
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

  var SECTION_NAMES = { now: ['Now', 'now'], today: ['Today', 'inbox'] };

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
    var a = add(li, el('a'));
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

  function foldItem(f) {
    var a = el('a');
    a.setAttribute('href', f.href);
    a.setAttribute('data-fold', f.view);
    add(a, icon(f.view));
    add(a, el('span', 'nm', f.name));
    add(a, el('span', 'who', f.authors));
    var n = add(a, el('span', 'n'));
    add(n, el('span', 'sr-only', ', threads '));
    add(n, el('span', null, f.count + (f.more ? '+' : '')));
    return a;
  }

  // draw puts doc's rows and folds in rows and fold, replacing what they
  // held; with doc null, nothing.
  function draw(doc, rows, fold, now) {
    rows.replaceChildren();
    fold.replaceChildren();
    if (!doc) return;
    var sec = '';
    doc.rows.forEach(function (r) {
      if (doc.sections && r.sec !== sec) {
        sec = r.sec;
        rows.appendChild(sectionItem(sec));
      }
      rows.appendChild(rowItem(r, now));
    });
    doc.fold.forEach(function (f) { fold.appendChild(foldItem(f)); });
  }

  // dates sets every drawn row's date again from its datetime, as now
  // reads it.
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
    MAX_BYTES: MAX_BYTES, LEVELS: LEVELS, DECIDERS: DECIDERS, WHY_KINDS: WHY_KINDS, WHY_BY: WHY_BY, KEEP_MS: KEEP_MS, AHEAD_MS: AHEAD_MS,
    snapshot: snapshot, record: record, fresh: fresh, digest: digest, judge: judge, shortDate: shortDate, ago: ago, syncLine: syncLine,
    read: read, mark: mark, recordMark: recordMark, forgetMark: forgetMark, store: store, renew: renew, eraseAll: eraseAll, eraseIf: eraseIf,
    draw: draw, dates: dates,
  });
})();
if (typeof module === 'object' && module.exports) module.exports = pneuList;
