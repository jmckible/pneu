// worker.js: the local variant's service worker, scope /local/. It answers
// the launch navigation and the shell's files from Cache Storage and
// nothing else: every other request, the rows included, goes to the
// network as if there were no worker.
//
// This script is the only thing trusted. The server writes SHELL into it:
// the version and, for each URL it may answer, the SHA-256 and type of the
// only bytes it may answer with. Cache Storage is open to any script in
// the origin, so a cached file is checked against that hash every time it
// is served, and the headers it goes out with are this script's, never
// what the cache held. A file that fails is fetched from the server.
'use strict';

const SHELL = /*SHELL*/null;
const CACHE = 'shell-' + SHELL.version;

async function sha256(buf) {
  const d = new Uint8Array(await crypto.subtle.digest('SHA-256', buf));
  let s = '';
  for (const b of d) s += b.toString(16).padStart(2, '0');
  return s;
}

// A version is installed whole or not at all: every file fetched past the
// HTTP cache and checked before any is stored, so a download that stops
// or differs leaves the worker and the shell that were there.
self.addEventListener('install', (e) => {
  e.waitUntil((async () => {
    const got = await Promise.all(Object.keys(SHELL.files).map(async (key) => {
      const res = await fetch(key, { cache: 'no-store' });
      if (!res.ok || res.redirected || res.type !== 'basic') throw new Error('shell file refused');
      const buf = await res.arrayBuffer();
      if (await sha256(buf) !== SHELL.files[key].sha256) throw new Error('shell file is not what its hash says');
      return [key, buf];
    }));
    const cache = await caches.open(CACHE);
    await Promise.all(got.map(([key, buf]) => cache.put(key, new Response(buf))));
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const name of await caches.keys()) {
      if (name !== CACHE) await caches.delete(name);
    }
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', (e) => {
  const r = e.request;
  const u = new URL(r.url);
  if (r.method !== 'GET' || u.origin !== self.location.origin) return;
  const key = u.pathname + u.search;
  const file = SHELL.files[key];
  if (!file) return;
  // The document only as a top-level navigation, a file never as one.
  const doc = key === '/local/';
  if (doc !== (r.mode === 'navigate') || (doc && r.destination !== 'document')) return;
  e.respondWith(serve(key, file, r));
});

async function serve(key, file, request) {
  try {
    const hit = await (await caches.open(CACHE)).match(key);
    if (hit) {
      const buf = await hit.arrayBuffer();
      if (await sha256(buf) === file.sha256) {
        return new Response(buf, {
          status: 200,
          headers: {
            'Content-Type': file.type,
            'Content-Security-Policy': SHELL.csp,
            'Cache-Control': 'no-store',
            'X-Content-Type-Options': 'nosniff',
            'Referrer-Policy': 'no-referrer',
          },
        });
      }
    }
  } catch (err) { /* the network answers */ }
  return fetch(request);
}
