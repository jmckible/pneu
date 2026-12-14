// The local inbox's service worker, scope /phone/app/ (docs/phone-local.md,
// "The design" and "As built: 1b"). It answers two things from the phone:
// the launch navigation to /phone/app/ and a GET of one of the shell's
// files at its exact URL. Every other request returns before respondWith,
// its body and headers unread, and goes to the server as if there were
// no worker.
//
// This script is what is trusted, not Cache Storage, which any script in
// the origin can write. The server writes SHELL into it: for the document
// and each file, the URL, the SHA-256 and type of the only bytes it may be
// answered with, and the document's headers, from the server's own policy
// class. A version is whole or not at all, at install and again at every
// launch; every answer is re-hashed as it is served and goes out with
// this script's headers, never the cache's. Its own response policy
// (phone-shell-worker) lets it reach its origin and nothing else.
'use strict';

var SHELL = /*SHELL*/null;
// Every cache this worker makes is named PREFIX and its version; activate
// deletes only this prefix's others.
var PREFIX = 'pneu-shell-';
var CACHE = PREFIX + SHELL.version;
var ORIGIN = self.location.origin;
var DOC_URL = ORIGIN + SHELL.document.url;
var FILES = new Map(SHELL.files.map(function (f) { return [ORIGIN + f.url, f]; }));
// ALL is every URL of the version, the document first.
var ALL = [SHELL.document].concat(SHELL.files);

// What asking the server for a listed URL came to, short of its bytes:
// no answer at all, or an answer that isn't the listed bytes.
var UNREACHED = 'unreached';
var WRONG = 'wrong';

function hex(buf) {
  var b = new Uint8Array(buf);
  var s = '';
  for (var i = 0; i < b.length; i++) s += (b[i] < 16 ? '0' : '') + b[i].toString(16);
  return s;
}

async function hashes(buf, sum) {
  return hex(await crypto.subtle.digest('SHA-256', buf)) === sum;
}

// fetchChecked is url from the server past the HTTP cache: {buf} when the
// answer is a 200 of this origin's, not a redirect, whose bytes hash to
// sum; UNREACHED when the fetch threw or its body broke off; WRONG for
// any other answer. A redirect is an answer ('manual'), not a failure.
async function fetchChecked(url, sum) {
  var res;
  try {
    res = await fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual' });
  } catch (err) {
    return UNREACHED;
  }
  if (res.status !== 200 || res.redirected || res.type !== 'basic') return WRONG;
  var buf;
  try {
    buf = await res.arrayBuffer();
  } catch (err) {
    return UNREACHED;
  }
  return (await hashes(buf, sum)) ? { buf: buf } : WRONG;
}

// fromCache is url's bytes from this version's cache, only if they hash
// to sum; null otherwise. caches.match with a cacheName creates nothing.
async function fromCache(url, sum) {
  try {
    var hit = await caches.match(url, { cacheName: CACHE });
    if (!hit) return null;
    var buf = await hit.arrayBuffer();
    return (await hashes(buf, sum)) ? buf : null;
  } catch (err) {
    return null;
  }
}

// store puts bytes that have hashed as listed back in this version's
// cache. A write that fails is left for the next launch to repair.
async function store(url, buf) {
  try {
    var cache = await caches.open(CACHE);
    await cache.put(url, new Response(buf));
  } catch (err) {
    /* the next launch repairs it */
  }
}

// A version is installed whole or not at all: every URL fetched and
// checked before any is stored, so a download that stops or differs
// rejects the install and the version that was serving keeps serving. A
// failure part way through deletes what it had written. A cache's name
// is its version, which every byte in it determines.
self.addEventListener('install', function (e) {
  e.waitUntil((async function () {
    try {
      var got = await Promise.all(ALL.map(async function (f) {
        var r = await fetchChecked(ORIGIN + f.url, f.sha256);
        if (!r.buf) throw new Error('a shell file is not what its hash says');
        return [ORIGIN + f.url, r.buf];
      }));
      var cache = await caches.open(CACHE);
      await Promise.all(got.map(function (g) { return cache.put(g[0], new Response(g[1])); }));
    } catch (err) {
      try { await caches.delete(CACHE); } catch (e2) { /* nothing more to undo */ }
      throw err;
    }
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', function (e) {
  e.waitUntil((async function () {
    var names = await caches.keys();
    await Promise.all(names.filter(function (n) { return n.indexOf(PREFIX) === 0 && n !== CACHE; })
      .map(function (n) { return caches.delete(n); }));
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', function (e) {
  var r = e.request;
  if (r.method !== 'GET') return;
  if (r.url === DOC_URL) {
    if (r.mode !== 'navigate' || r.destination !== 'document') return;
    var answered = serveDocument(r);
    e.respondWith(answered);
    // Finding a newer build never waits on the page's script, which a
    // broken version may not run. After the answer, so a version that
    // activates meanwhile doesn't delete the cache this launch is reading.
    e.waitUntil(answered.then(checkUpdate, checkUpdate));
    return;
  }
  var f = FILES.get(r.url);
  if (!f || r.mode === 'navigate') return;
  e.respondWith(serveFile(r.url, f));
});

// checkUpdate asks for this registration's script again; an error (a
// registration this launch retired, a server out of reach) is the next
// launch's to retry.
async function checkUpdate() {
  try {
    await self.registration.update();
  } catch (err) {
    /* the next launch asks again */
  }
}

// whole is the version made whole: every listed URL in this version's
// cache with its listed bytes, any that isn't fetched again and put back.
// {doc} with the document's checked bytes when that holds; WRONG when the
// server answered anything else for any of them; UNREACHED when what was
// missing couldn't be fetched at all.
async function whole() {
  var got = await Promise.all(ALL.map(async function (f) {
    var url = ORIGIN + f.url;
    var buf = await fromCache(url, f.sha256);
    if (buf) return { buf: buf };
    var r = await fetchChecked(url, f.sha256);
    if (r.buf) await store(url, r.buf);
    return r;
  }));
  if (got.some(function (g) { return g === WRONG; })) return WRONG;
  if (got.some(function (g) { return g === UNREACHED; })) return UNREACHED;
  return { doc: got[0].buf };
}

// serveDocument is the launch: from the phone only when the version is
// whole, so a document is never answered whose files can't be. When the
// server can't be reached the request goes to the network as it was, and
// the registration stays for the next launch to repair. When the server
// answered with something other than the listed bytes, this version has
// nothing verified to serve and never will (a later build, or a session
// gone), so the worker retires and passes the request on: the next launch
// is a real navigation the server answers itself, with the shell of its
// current build or the gate. Retiring matters because WebKit sends a
// worker's pass-through of a navigation as a same-origin fetch that isn't
// a navigation: a phone without a session would get a bare 403, not the
// gate, at every launch while the worker stayed.
async function serveDocument(request) {
  var v = await whole();
  if (v.doc) return new Response(v.doc, { status: 200, headers: [['Content-Type', SHELL.document.type]].concat(SHELL.document.headers) });
  if (v === WRONG) {
    try {
      await self.registration.unregister();
    } catch (err) {
      /* the next launch tries again */
    }
  }
  return fetch(request);
}

// serveFile is a shell file: from the phone, or from the server past the
// HTTP cache and put back, only as the bytes its URL names; an error
// otherwise, so a document never runs a script that isn't the one it
// names.
async function serveFile(url, f) {
  var buf = await fromCache(url, f.sha256);
  if (!buf) {
    var r = await fetchChecked(url, f.sha256);
    if (!r.buf) return Response.error();
    buf = r.buf;
    await store(url, buf);
  }
  return new Response(buf, { status: 200, headers: [['Content-Type', f.type], ['Cache-Control', 'no-store'], ['X-Content-Type-Options', 'nosniff']] });
}
