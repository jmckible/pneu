// pneu's service worker, on the phone's origin only (docs/phone.md, "The
// service worker" and "As built: step 5a"). It shows what the server
// pushes and opens what a notification names; nothing else. No fetch
// handler, no storage, and no network: its own response policy
// (phone-worker, default-src 'none') forbids any, and a test reads this
// file and fails on any call that would try.
'use strict';

var MAX_TITLE = 64;
var MAX_BODY = 400;
var TAG_RE = /^[a-z0-9-]{1,64}$/;
// The thread route's account (config.ValidName) and thread id (read.go
// threadIDRE), exactly.
var NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/;
var THREAD_RE = /^[0-9a-f]{1,64}$/;

// plain is a payload string as bounded plain text: control characters
// out, at most max code points. The Notification API takes text only.
function plain(v, max) {
  if (typeof v !== 'string') return '';
  var s = v.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/g, ' ').trim();
  var cps = Array.from(s);
  return cps.length > max ? cps.slice(0, max - 1).join('') + '…' : s;
}

// target is where a notification opens: a path matching the thread
// route exactly, or "/". Nothing else, never another origin.
function target(path) {
  if (typeof path !== 'string') return '/';
  var m = /^\/t\/([^/?#]+)\/([^/?#]+)$/.exec(path);
  if (!m || !NAME_RE.test(m[1]) || !THREAD_RE.test(m[2])) return '/';
  return path;
}

// payload reads a push's data as the server writes it: one JSON object,
// v 1. Anything else still shows a notification (iOS requires one for
// every push), saying only that.
function payload(data) {
  var o = null;
  try { o = data ? data.json() : null; } catch (e) { o = null; }
  if (!o || typeof o !== 'object' || Array.isArray(o) || o.v !== 1) {
    return { title: 'pneu', body: 'Something new in pneu.', tag: '', path: '/', badge: -1 };
  }
  var badge = typeof o.badge === 'number' && o.badge >= 0 && o.badge <= 9999 && Math.floor(o.badge) === o.badge ? o.badge : -1;
  return {
    title: plain(o.title, MAX_TITLE) || 'pneu',
    body: plain(o.body, MAX_BODY),
    tag: typeof o.tag === 'string' && TAG_RE.test(o.tag) ? o.tag : '',
    path: target(o.path),
    badge: badge,
  };
}

// A changed script takes over at once: there is no page in the scope to
// wait for.
self.addEventListener('install', function () { self.skipWaiting(); });

self.addEventListener('push', function (e) {
  var p = payload(e.data);
  var opts = { body: p.body, data: { path: p.path } };
  if (p.tag) opts.tag = p.tag;
  var shown = self.registration.showNotification(p.title, opts);
  var badged = p.badge >= 0 && self.navigator && typeof self.navigator.setAppBadge === 'function'
    ? self.navigator.setAppBadge(p.badge).catch(function () { /* the notification is what counts */ })
    : null;
  e.waitUntil(badged ? Promise.all([shown, badged]) : shown);
});

// openWindow at once, inside the click's own activation: the app's pages
// are outside the scope, so no window of them is this worker's to
// navigate.
self.addEventListener('notificationclick', function (e) {
  e.notification.close();
  var d = e.notification.data;
  var url = new URL(target(d && d.path), self.location.origin).href;
  e.waitUntil(self.clients.openWindow(url));
});

// The subscription was renewed or dropped by the browser: there is
// nothing to tell the server from here (no network), so the next page
// that opens finds the new one and sends it, through the confirmation.
self.addEventListener('pushsubscriptionchange', function () {});

// The page's probe (notify.js): whether this worker runs under its own
// policy, which forbids eval as it forbids the network. Answered to the
// asking page only, with one boolean.
self.addEventListener('message', function (e) {
  if (!e.data || e.data.probe !== 'policy' || !e.source || typeof e.source.postMessage !== 'function') return;
  var applied = false;
  try { new Function('return 0')(); } catch (err) { applied = true; }
  e.source.postMessage({ probe: 'policy', applied: applied });
});
