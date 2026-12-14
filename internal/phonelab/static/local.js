// local.js: the local variant's page. It shows this phone's copy of the
// rows from IndexedDB and asks the server for the current ones, the two
// started independently: nothing the network does, a hang included, holds
// the copy back. The server's answer replaces the copy in one transaction
// and the rows in place.
(function () {
  'use strict';

  var Lab = window.Lab;
  var DB = 'lab', STORE = 'snap', KEY = 'inbox';
  var REFRESH_WAIT = 20000, UPDATE_WAIT = 25000;
  var rowsEl = document.getElementById('rows');
  var shown = null;   // the snapshot on screen
  var copy = 'reading';    // this phone's store: reading, read, none or broken
  var refresh = 'waiting'; // the server's answer: waiting, ok or failed
  var erased = false; // Erase was pressed: nothing later may write or draw
  var pending = 2;    // the refresh and the worker's update, before the result is final

  function settle() { if (--pending === 0) Lab.finish(); }
  function noop() {}

  function openDB() {
    return new Promise(function (resolve, reject) {
      var r = indexedDB.open(DB, 1);
      r.onupgradeneeded = function () { r.result.createObjectStore(STORE); };
      r.onsuccess = function () { resolve(r.result); };
      r.onerror = r.onblocked = function () { reject(r.error); };
    });
  }
  function read(db) {
    return new Promise(function (resolve, reject) {
      var r = db.transaction(STORE, 'readonly').objectStore(STORE).get(KEY);
      r.onsuccess = function () { resolve(r.result); };
      r.onerror = function () { reject(r.error); };
    });
  }
  function write(db, snap) {
    return new Promise(function (resolve, reject) {
      var tx = db.transaction(STORE, 'readwrite');
      tx.objectStore(STORE).put(snap, KEY);
      tx.oncomplete = resolve;
      tx.onerror = tx.onabort = function () { reject(tx.error); };
    });
  }

  function text(v, max) { return typeof v === 'string' && v.length <= max; }
  // valid holds a snapshot to its bounds, read back from storage as well
  // as fresh from the server: page script can write that store too.
  function valid(s) {
    if (!s || typeof s !== 'object' || !Number.isInteger(s.gen) || s.gen < 0 || s.gen > 1e6) return false;
    if (typeof s.fetched !== 'number' || !(s.fetched > 0)) return false;
    if (!Array.isArray(s.rows) || s.rows.length > 200) return false;
    return s.rows.every(function (r) {
      return r && typeof r === 'object' && typeof r.id === 'string' && /^[a-z0-9]{1,32}$/.test(r.id) &&
        text(r.from, 200) && text(r.subject, 300) && text(r.snippet, 300) && text(r.date, 40) &&
        typeof r.unread === 'boolean';
    });
  }

  function span(cls, value) {
    var e = document.createElement('span');
    e.className = cls;
    e.textContent = value;
    return e;
  }
  function render(snap) {
    rowsEl.replaceChildren.apply(rowsEl, snap.rows.map(function (r) {
      var row = document.createElement('div');
      row.className = r.unread ? 'row unread' : 'row';
      row.append(span('from', r.from), span('date', r.date), span('subject', r.subject), span('snippet', r.snippet));
      return row;
    }));
  }
  function clock(t) {
    var x = new Date(t);
    return x.getHours() + ':' + String(x.getMinutes()).padStart(2, '0');
  }
  // status says where the rows on screen came from, from what both the
  // store and the server have said so far: the two finish in either
  // order, and neither's line may stand in for the other's.
  function status() {
    if (erased) return;
    var text = '';
    if (refresh === 'ok') text = 'Checked with the server just now.';
    else if (refresh === 'failed') {
      text = shown
        ? "Can't reach the server. This is the phone's copy from " + clock(shown.fetched) + '.'
        : "Can't reach the server, and nothing is saved on this phone yet.";
    } else if (shown) text = "This phone's copy, last checked " + clock(shown.fetched) + '.';
    else if (copy === 'none') text = 'Nothing is saved on this phone yet. It needs a connection.';
    else if (copy === 'broken') text = "This phone's storage isn't available. It needs a connection.";
    Lab.state(text);
  }

  var db = openDB();
  db.then(read).then(function (snap) {
    copy = valid(snap) ? 'read' : 'none';
    // The server answered first: its rows are newer than any copy.
    if (!erased && !shown && copy === 'read') {
      shown = snap;
      render(snap);
      Lab.rows('idb', (Date.now() - snap.fetched) / 1000);
    }
    status();
  }, function () {
    copy = 'broken';
    status();
  });

  var ctl = new AbortController();
  var timer = setTimeout(function () { ctl.abort(); }, REFRESH_WAIT);
  fetch('/data/rows.json', { cache: 'no-store', signal: ctl.signal })
    .then(function (res) {
      if (!res.ok) throw new Error('refused');
      return res.json();
    })
    .then(function (j) {
      clearTimeout(timer);
      if (erased) return;
      var snap = { gen: j && j.gen, rows: j && j.rows, fetched: Date.now() };
      if (!valid(snap)) throw new Error('invalid');
      var same = !!shown && shown.gen === snap.gen;
      Lab.set('fresh', Lab.now());
      Lab.set('fresh_result', same ? 'same' : 'ok');
      if (!same) render(snap);
      if (!shown) Lab.rows('network', 0);
      shown = snap;
      refresh = 'ok';
      status();
      return db.then(function (d) { return write(d, snap); }).catch(noop);
    })
    .catch(function () {
      clearTimeout(timer);
      if (erased) return;
      Lab.set('fresh_result', ctl.signal.aborted ? 'timeout' : 'error');
      refresh = 'failed';
      status();
    })
    .then(settle);

  // The worker: registered on every load, and asked to check for a new
  // version each time, as the app's page would.
  (function () {
    var sw = navigator.serviceWorker;
    if (!sw) { Lab.set('update', 'unsupported'); settle(); return; }
    var done = false;
    function end(result) {
      if (done) return;
      done = true;
      Lab.set('update', result);
      settle();
    }
    setTimeout(function () { end('timeout'); }, UPDATE_WAIT);
    // watch follows a new version to the end of its install. The same
    // worker can be handed in twice (updatefound, and update()'s own
    // answer): a result already given isn't taken back.
    function watch(w) {
      if (!w) return false;
      if (!done) Lab.set('update', 'found');
      function look() {
        if (w.state === 'installed' || w.state === 'activating' || w.state === 'activated') end('installed');
        else if (w.state === 'redundant') end('redundant');
      }
      w.addEventListener('statechange', look);
      look();
      return true;
    }
    sw.register('/local/worker.js', { scope: '/local/', updateViaCache: 'none' }).then(function (reg) {
      var found = watch(reg.installing);
      reg.addEventListener('updatefound', function () { found = watch(reg.installing) || found; });
      return reg.update().then(function () {
        if (!found && !watch(reg.installing)) end('none');
      });
    }).catch(function () { end('error'); });
  })();

  document.getElementById('erase').addEventListener('click', function () {
    erased = true;
    ctl.abort();
    var sw = navigator.serviceWorker;
    Promise.all([
      window.caches ? caches.keys().then(function (ks) { return Promise.all(ks.map(function (k) { return caches.delete(k); })); }) : null,
      db.then(function (x) { x.close(); }, noop).then(function () {
        return new Promise(function (resolve) {
          var r = indexedDB.deleteDatabase(DB);
          r.onsuccess = r.onerror = r.onblocked = resolve;
        });
      }),
      sw ? sw.getRegistrations().then(function (rs) { return Promise.all(rs.map(function (r) { return r.unregister(); })); }) : null
    ]).then(function () {
      shown = null;
      rowsEl.replaceChildren();
      Lab.state('Erased: the rows, the shell and the worker. The next launch needs a connection.');
    }, function () {
      Lab.state("Couldn't erase everything.");
    });
  });
})();
