// The browser half of scripts/trackeval (docs/trackers.md, section 1):
// assemble each extracted body through the shipping mailframe.js, as the
// desk renders a message whose images the server hasn't fetched yet, and
// print one JSON summary of image hosts, link hosts and query parameter
// names, counted.
//
//   node scripts/trackeval.mjs <dir>
//
// <dir> is the script's private temp dir: <dir>/bodies holds the
// extractor's manifest.json and bodies, <dir>/profile becomes Chromium's
// profile. The browser, its blocked network and the local server are
// scripts/evalbrowser.mjs, shared with ctaeval. Nothing here renders a
// frame: the assembled document is only parsed (DOMParser, inert), so not
// even a blocked request is made for an image.
//
// What leaves the page is hostnames, parameter names and counts, and what
// is printed is fewer. A hostname or a name is mail content too, and a
// hostname can itself identify the recipient (a subdomain made for one
// person), so rare ones are aggregated: a host is printed only if it is a
// canonical lowercase hostname of at most 100 characters seen in at least
// 2 messages, a parameter name only if it came from a name=value pair,
// matches /^[A-Za-z][A-Za-z0-9_.-]{0,39}$/ and is used by at least 2
// distinct senders. Everything else is counted as '(other)', which no
// real host or name can be. Sender domains stay in node, as set members
// that are counted and never printed. The output is one JSON.stringify'd
// object; a failure is a fixed category word, and nothing from the
// browser's stderr, its console or a page error is passed on.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createServer as serve, inBrowser, staticFile } from './evalbrowser.mjs';

const PAGE = `<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src data:">
<script src="/static/purify.min.js"></script><script src="/eval.js"></script><script src="/static/trackers.js"></script><script src="/static/mailframe.js"></script>
</head><body></body></html>`;

// pageEval runs in the page, as evalOne (its source is served, never
// called in node). It assembles a body and returns: the receipt pixels
// mailframe.js dropped ({host, why}); the remote image URLs the frame would
// ask for or load, per host ([host, count]), each once a message: what the
// frame lists (unmapped), and the https URLs the assembled document still
// holds where they would load as an image (img src, video poster, a drawn
// background, SVG image href, CSS url() in style attributes and <style>),
// which unmapped holds too but for its cap of 100 (at most 2,048 bytes,
// as unmapped); and per
// surviving http(s) a[href]/area[href], its host, the names of its query
// parameters, and those whose value, decoded once, parses as an absolute
// http(s) URL.
/* eslint-disable */
function pageEval(html) {
  var OTHER = '(other)';
  var LABEL = '[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?';
  var HOST = new RegExp('^(?=.{1,100}$)(?:' + LABEL + '\\.)*' + LABEL + '$');
  var NAME = /^[A-Za-z][A-Za-z0-9_.-]{0,39}$/;
  var host = function (h) { h = String(h).toLowerCase().replace(/\.+$/, ''); return HOST.test(h) ? h : OTHER; };
  var name = function (n) { return NAME.test(n) ? n : OTHER; };
  var origin = location.origin;
  var qsa = function (root, sel) { return Array.prototype.slice.call(Document.prototype.querySelectorAll.call(root, sel)); };
  var attr = function (el, n) { return Element.prototype.getAttribute.call(el, n); };

  var built = Pneu.assembleMailDocument(String(html), {}, origin, {});
  var doc = new DOMParser().parseFromString(built.srcdoc, 'text/html');

  // Each URL once: the frame asks for it once, and loads it once.
  var seen = new Set();
  var keep = function (raw) {
    var s = String(raw).trim(), u;
    if (seen.has(s) || !/^https:\/\//i.test(s) || new TextEncoder().encode(s).length > 2048) return;
    try { u = new URL(s); } catch (e) { return; }
    if (u.protocol !== 'https:' || u.origin === origin) return;
    seen.add(s);
  };
  built.unmapped.forEach(keep);
  var CSS_URL = /url\(\s*(?:"((?:[^"\\]|\\[\s\S])*)"|'((?:[^'\\]|\\[\s\S])*)'|([^"'()\s]+))\s*\)/gi;
  var cssURLs = function (css) {
    var out = [];
    CSS_URL.lastIndex = 0;
    for (var m; (m = CSS_URL.exec(css));) {
      var s = m[1] !== undefined ? m[1] : m[2] !== undefined ? m[2] : m[3];
      out.push(s.replace(/\\([0-9a-f]{1,6})\s?/gi, function (_, hex) {
        var cp = parseInt(hex, 16);
        return cp > 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : '�';
      }).replace(/\\([\s\S])/g, '$1'));
    }
    return out;
  };
  qsa(doc, 'img[src]').forEach(function (el) { keep(attr(el, 'src')); });
  qsa(doc, 'video[poster]').forEach(function (el) { keep(attr(el, 'poster')); });
  qsa(doc, 'body[background], table[background], thead[background], tbody[background], tfoot[background], tr[background], td[background], th[background]')
    .forEach(function (el) { keep(attr(el, 'background')); });
  qsa(doc, 'svg image').forEach(function (el) {
    keep(attr(el, 'href') || el.getAttributeNS('http://www.w3.org/1999/xlink', 'href') || '');
  });
  qsa(doc, '[style]').forEach(function (el) { cssURLs(attr(el, 'style')).forEach(keep); });
  qsa(doc, 'style').forEach(function (el) { cssURLs(el.textContent).forEach(keep); });
  var kept = new Map();
  seen.forEach(function (s) {
    var h = host(new URL(s).hostname);
    kept.set(h, (kept.get(h) || 0) + 1);
  });

  var links = [];
  qsa(doc, 'a[href], area[href]').forEach(function (el) {
    var u;
    try { u = new URL(attr(el, 'href').trim()); } catch (e) { return; }
    if (u.protocol !== 'https:' && u.protocol !== 'http:') return;
    var params = [], unwrap = [];
    u.search.slice(1).split('&').forEach(function (pair) {
      if (!pair) return;
      var eq = pair.indexOf('=');
      var rawName = eq < 0 ? pair : pair.slice(0, eq), rawValue = eq < 0 ? '' : pair.slice(eq + 1);
      var n, v, w;
      // A bare token (no '=') is never a name.
      try { n = eq < 0 ? OTHER : name(decodeURIComponent(rawName)); } catch (e) { n = OTHER; }
      if (params.indexOf(n) < 0) params.push(n);
      try { v = decodeURIComponent(rawValue); } catch (e) { v = rawValue; }
      try { w = new URL(v); } catch (e) { return; }
      if ((w.protocol === 'https:' || w.protocol === 'http:') && unwrap.indexOf(n) < 0) unwrap.push(n);
    });
    links.push({ host: host(u.hostname), params: params, unwrap: unwrap });
  });

  return {
    dropped: built.trackers.map(function (t) { return { host: host(t.host), why: t.why === 'shape' ? 'shape' : 'host' }; }),
    trackersMore: built.trackersMore,
    kept: Array.from(kept.entries()),
    links: links,
  };
}
/* eslint-enable */

// createServer serves the page, eval.js and the three shipping scripts, and
// nothing else: no route reads the temp dir. A request whose Host isn't
// the server's own address (a rebinding page in another browser) gets 403.
export function createServer() {
  return serve({
    '/': { type: 'text/html; charset=utf-8', body: PAGE },
    // Pneu first: trackers.js, which follows, assigns into it.
    '/eval.js': { type: 'text/javascript', body: 'window.Pneu = window.Pneu || {};\nwindow.evalOne = ' + pageEval.toString() + ';' },
    '/static/purify.min.js': staticFile('purify.min.js'),
    '/static/trackers.js': staticFile('trackers.js'),
    '/static/mailframe.js': staticFile('mailframe.js'),
  });
}

export const CAP = 200;

// cap sorts entries, keeps the first CAP and says how many more there were.
function cap(entries, order) {
  entries.sort(order);
  return [entries.slice(0, CAP), Math.max(0, entries.length - CAP)];
}

// The rarity thresholds: a host printed is in at least MIN_MESSAGES
// messages (per list), a parameter name used by at least MIN_SENDERS
// distinct senders.
export const MIN_MESSAGES = 2, MIN_SENDERS = 2;
export const OTHER = '(other)';

// summarize turns the page's per-message results (null for a message that
// failed) and each message's sender domain into the one summary object.
// The domains are counted, never put in it. A first pass counts how often
// each host and name occurs; the second aggregates with the rare ones
// folded into OTHER.
export function summarize(domains, results, blocked) {
  const ok = results.map((r, i) => [r, domains[i]]).filter(([r]) => r);
  const imageSeen = new Map(), linkSeen = new Map(), senders = new Map();
  const tally = (m, k, v) => { if (!m.has(k)) m.set(k, new Set()); m.get(k).add(v); };
  ok.forEach(([r, domain], i) => {
    for (const d of r.dropped) tally(imageSeen, d.host, i);
    for (const [h] of r.kept) tally(imageSeen, h, i);
    for (const l of r.links) {
      tally(linkSeen, l.host, i);
      for (const n of l.params) tally(senders, n, domain);
    }
  });
  const fold = (seen, min) => (k) => (seen.has(k) && seen.get(k).size >= min ? k : OTHER);
  const imageHost = fold(imageSeen, MIN_MESSAGES), linkHost = fold(linkSeen, MIN_MESSAGES), param = fold(senders, MIN_SENDERS);

  const images = new Map(), linkHosts = new Map(), params = new Map();
  let trackersMore = 0;
  const get = (m, k, make) => { if (!m.has(k)) m.set(k, make()); return m.get(k); };
  ok.forEach(([r, domain]) => {
    trackersMore += r.trackersMore || 0;
    const seen = new Set();
    const img = (raw) => {
      const h = imageHost(raw);
      const e = get(images, h, () => ({ host: h, messages: 0, droppedHost: 0, droppedShape: 0, kept: 0 }));
      if (!seen.has(h)) { seen.add(h); e.messages++; }
      return e;
    };
    for (const d of r.dropped) img(d.host)[d.why === 'shape' ? 'droppedShape' : 'droppedHost']++;
    for (const [h, n] of r.kept) img(h).kept += n;

    const hosts = new Set();
    for (const l of r.links) {
      const h = linkHost(l.host);
      const e = get(linkHosts, h, () => ({ host: h, messages: 0, links: 0, urlParams: new Map() }));
      if (!hosts.has(h)) { hosts.add(h); e.messages++; }
      e.links++;
      for (const n of new Set(l.unwrap.map(param))) e.urlParams.set(n, (e.urlParams.get(n) || 0) + 1);
      for (const n of new Set(l.params.map(param))) {
        const p = get(params, n, () => ({ name: n, senders: new Set(), links: 0 }));
        p.senders.add(domain);
        p.links++;
      }
    }
  });

  const byName = (a, b) => (a < b ? -1 : a > b ? 1 : 0);
  const [imageHosts, imageHostsMore] = cap([...images.values()], (a, b) =>
    (b.droppedShape + b.droppedHost) - (a.droppedShape + a.droppedHost) || b.messages - a.messages || byName(a.host, b.host));
  const [lh, linkHostsMore] = cap([...linkHosts.values()], (a, b) =>
    b.messages - a.messages || b.links - a.links || byName(a.host, b.host));
  const [ps, paramsMore] = cap([...params.values()].map((p) => ({ name: p.name, senders: p.senders.size, links: p.links })), (a, b) =>
    b.senders - a.senders || b.links - a.links || byName(a.name, b.name));
  return {
    messages: results.length, errors: results.length - ok.length, blockedRequests: blocked, trackersMore,
    imageHosts, imageHostsMore,
    linkHosts: lh.map((h) => {
      const [u, more] = cap([...h.urlParams], (a, b) => b[1] - a[1] || byName(a[0], b[0]));
      const e = { host: h.host, messages: h.messages, links: h.links, urlParams: Object.fromEntries(u) };
      if (more) e.urlParamsMore = more;
      return e;
    }),
    linkHostsMore,
    params: ps, paramsMore,
  };
}

async function main(dir) {
  const bodies = path.join(dir, 'bodies');
  const manifest = JSON.parse(fs.readFileSync(path.join(bodies, 'manifest.json'), 'utf8')) || [];
  const results = [];
  let blocked = 0;
  if (manifest.length) {
    blocked = await inBrowser(dir, createServer(), async ({ call, dead }) => {
      for (let i = 0; i < manifest.length; i++) {
        try {
          const html = fs.readFileSync(path.join(bodies, manifest[i].file), 'utf8');
          results.push(await call(html, 20000, 'message ' + i));
        } catch (e) {
          // Counted, not described: the error could quote the message.
          if (dead()) throw e;
          results.push(null);
        }
      }
    });
  }
  process.stdout.write(JSON.stringify(summarize(manifest.map((m) => m.domain), results, blocked)) + '\n');
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [dir] = process.argv.slice(2);
  if (!dir) { console.error('usage: node scripts/trackeval.mjs <dir>'); process.exit(2); }
  // Node's own report of an error outside main (a malformed DevTools
  // message, say) would quote it: a category instead.
  const fail = () => { console.error('trackeval: the browser run failed'); process.exit(1); };
  process.on('uncaughtException', fail);
  process.on('unhandledRejection', fail);
  try {
    await main(dir);
  } catch (e) {
    // A category, never the error itself: it could quote a message.
    console.error('trackeval: ' + (/^chromium /.test(e && e.message) ? e.message : 'the browser run failed'));
    process.exitCode = 1;
  }
}
