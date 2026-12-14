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
// class. A version installs whole or not at all; every answer is re-hashed
// as it is served and goes out with this script's headers, never the
// cache's. Its own response policy (phone-shell-worker) lets it reach its
// origin and nothing else.
'use strict';

var SHELL = /*SHELL*/null;
// Every cache this worker makes is named PREFIX and its version; activate
// deletes only this prefix's others.
var PREFIX = 'pneu-shell-';
var CACHE = PREFIX + SHELL.version;
var ORIGIN = self.location.origin;
var DOC_URL = ORIGIN + SHELL.document.url;
var FILES = new Map(SHELL.files.map(function (f) { return [ORIGIN + f.url, f]; }));

function hex(buf) {
  var b = new Uint8Array(buf);
  var s = '';
  for (var i = 0; i < b.length; i++) s += (b[i] < 16 ? '0' : '') + b[i].toString(16);
  return s;
}

async function hashes(buf, sum) {
  return hex(await crypto.subtle.digest('SHA-256', buf)) === sum;
}

// fetchChecked is url's bytes from the server past the HTTP cache, only
// if the answer is a 200 of this origin's, not redirected, and the bytes
// hash to sum; null otherwise.
async function fetchChecked(url, sum) {
  try {
    var res = await fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'error' });
    if (res.status !== 200 || res.redirected || res.type !== 'basic') return null;
    var buf = await res.arrayBuffer();
    return (await hashes(buf, sum)) ? buf : null;
  } catch (err) {
    return null;
  }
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

// A version is installed whole or not at all: every URL fetched and
// checked before any is stored, so a download that stops or differs
// rejects the install and the version that was serving keeps serving.
// A cache's name is its version, which every byte in it determines.
self.addEventListener('install', function (e) {
  e.waitUntil((async function () {
    var all = [SHELL.document].concat(SHELL.files);
    var got = await Promise.all(all.map(async function (f) {
      var buf = await fetchChecked(ORIGIN + f.url, f.sha256);
      if (!buf) throw new Error('a shell file is not what its hash says');
      return [ORIGIN + f.url, buf];
    }));
    var cache = await caches.open(CACHE);
    await Promise.all(got.map(function (g) { return cache.put(g[0], new Response(g[1])); }));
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
    e.respondWith(serveDocument(r));
    return;
  }
  var f = FILES.get(r.url);
  if (!f || r.mode === 'navigate') return;
  e.respondWith(serveFile(r.url, f));
});

// serveDocument is the shell from the phone. A cached copy that is
// missing or doesn't hash goes to the network as the request was: the
// server's answer over TLS is trusted, and is the same shell.
async function serveDocument(request) {
  var buf = await fromCache(DOC_URL, SHELL.document.sha256);
  if (!buf) return fetch(request);
  return new Response(buf, { status: 200, headers: [['Content-Type', SHELL.document.type]].concat(SHELL.document.headers) });
}

// serveFile is a shell file: from the phone, or from the server past the
// HTTP cache, only as the bytes its URL names; an error otherwise, so a
// document never runs a script that isn't the one it names.
async function serveFile(url, f) {
  var buf = (await fromCache(url, f.sha256)) || (await fetchChecked(url, f.sha256));
  if (!buf) return Response.error();
  return new Response(buf, { status: 200, headers: [['Content-Type', f.type], ['Cache-Control', 'no-store'], ['X-Content-Type-Options', 'nosniff']] });
}
