// mailframe.js — the one path by which message HTML reaches the screen.
//
//   raw html → DOMPurify (inert DOMParser document) → post-process the DOM
//   (cid:, drops, links, then the image map) → CSP/referrer/base/style prepended to
//   <head> → serialize → iframe.srcdoc on a sandbox with no allow-scripts.
//
// Used by app.js and by testdata/hostile/harness.html; any change here is
// checked with testdata/hostile/run.sh (AGENTS.md). Case numbers below refer
// to testdata/hostile/README.md.
//
// Layers, in order of what they are trusted for:
//   sandbox — the script wall. Never add allow-scripts: with allow-same-origin
//             a single script in the frame owns the app (top.__pwned).
//   CSP     — the network wall. DOMPurify does not parse CSS, so every url()
//             in style attributes and <style> (10–13, 26) is stopped here.
//   DOMPurify — depth: drops script/handlers/javascript: (01–04, 18–23, 31, 32),
//             and the elements that would act before or around CSP (06, 07,
//             08, 09).
//   JSON-LD — an uponSanitizeElement hook, live for the one sanitize call,
//             copies the text of ld+json scripts in the document tree for
//             the o action (46–53); nothing it reads goes back in.
//   post-processing — link targets (17), link cleaning (73), cid rewrite (15), srcset (24),
//             same-origin GETs (30), sizing (27, 28, 33), srcdoc as a DOM
//             property only (34), loopback/LAN/app-path image and CSS URLs
//             (35–37), receipt pixels (38).
//   quote fold — opts.fold: the trailing quote goes into a closed <details>
//             (foldQuote), which toggles without script. Layout only: a
//             mail can restyle or fake the pill, which hides nothing it
//             couldn't hide itself.
//
// Remote images never load from their own hosts (docs/trackers.md, 4c).
// The frame's img-src is this message's parts, this frame's generation of
// the server's image cache (/img/<account>/<gen>/) and data:, and never a
// scheme source: a remote URL the server hasn't fetched fails closed under
// CSP. Classification and every drop run on the URLs as the message wrote
// them (receipt hosts, beacons by shape, loopback, app paths); then one last
// pass rewrites the survivors the page's map (opts.images) holds to their
// /img paths and lists the rest (unmapped), which the page asks the server
// to fetch. What still reaches a sender is the server's one cookieless GET
// per image, when the page asks.
(function (global) {
  'use strict';

  // ---- pure: the frame's policy (node --test web/mailframe.test.js) --------

  // The frame's CSP (docs/trackers.md, Decisions: one image policy). Only
  // this message's parts and this frame's generation of the image cache,
  // not the whole origin: a same-origin GET to anything else is a request
  // the message has no business making. Never a scheme source: the desk's
  // app origin, loopback and the LAN are plain http, the phone's is https,
  // and either would let the message's CSS reach them, or any host it
  // chose. An empty base names nothing: data: alone.
  //
  // partsOnly is the phone's frame (docs/phone.md, "Mail on an HTTPS
  // origin"): until 4d it names no image base, whatever it is given.
  function cspFor(origin, imgBase, partBase, partsOnly) {
    var img = 'img-src ' + (imgBase && !partsOnly ? origin + imgBase + ' ' : '') + (partBase ? origin + partBase + ' ' : '') + 'data:';
    return "default-src 'none'; " + img + "; style-src 'unsafe-inline'; font-src data:";
  }

  // A base is exactly two already-escaped path segments under /part/ or
  // /img/, ending in '/', stable under URL normalisation (so a Message-ID
  // of '..' can't turn the prefix into something else); an image base's
  // second segment is the generation, 64 lowercase hex. Anything else
  // names nothing: '', on the desk too, since all of /part/ is every
  // account's parts. It lands in a CSP source expression and in CSS url()
  // text, so ';', ',', quotes, backslashes and whitespace are refused
  // outright, and '%' only as an escape. The two alternatives of a
  // segment's character share nothing, so the match is linear.
  var SEGMENT = "(?:[A-Za-z0-9\\-._~!$&()*+=:@]|%[0-9A-Fa-f]{2})+";
  var PART_BASE_OK = new RegExp('^/part/' + SEGMENT + '/' + SEGMENT + '/$');
  var IMG_BASE_OK = new RegExp('^/img/' + SEGMENT + '/[0-9a-f]{64}/$');
  function stableBase(raw, re, origin) {
    if (typeof raw !== 'string' || !re.test(raw)) return '';
    try {
      if (new URL(raw, origin).pathname !== raw) return '';
    } catch (e) { return ''; }
    return raw;
  }
  function partBaseFor(raw, origin) {
    return stableBase(raw, PART_BASE_OK, origin);
  }
  // partsOnly (the phone, until 4d): no image base at all.
  function imgBaseFor(raw, origin, partsOnly) {
    return partsOnly ? '' : stableBase(raw, IMG_BASE_OK, origin);
  }

  // imgBaseOf is the image base a map's own values name, for the page to
  // pass as opts.imgBase: everything up to and including each value's last
  // '/', the same for every value, its last segment gen. The server
  // escapes the account with Go's url.PathEscape, which isn't
  // encodeURIComponent, so the page reads the base rather than rebuild
  // it. '' when nothing is mapped (no base is needed) or the values
  // disagree; imgBaseFor still validates what this returns.
  var GEN = /^[0-9a-f]{64}$/;
  function imgBaseOf(images, gen) {
    if (typeof gen !== 'string' || !GEN.test(gen) || images === null || typeof images !== 'object') return '';
    var base = null;
    var keys = Object.keys(images);
    for (var i = 0; i < keys.length; i++) {
      var v = images[keys[i]];
      if (typeof v !== 'string') return '';
      var b = v.slice(0, v.lastIndexOf('/') + 1);
      if (base === null) base = b;
      else if (b !== base) return '';
    }
    if (!base || base.slice(-66) !== '/' + gen + '/') return '';
    return base;
  }

  // The frame's image map (docs/trackers.md, "The frame's options"). A URL
  // is in it only as an own property, and its value is used only if it is
  // the image base followed by a canonical decimal; anything else is
  // unmapped. Only an absolute https URL (written https://) of at most
  // 2,048 bytes as UTF-8 is ever mapped or listed: the fetcher takes
  // nothing else, and any other survivor never loads.
  var IMG_N = /^(?:0|[1-9][0-9]{0,8})$/;
  var IMG_URL_MAX = 2048;
  var IMG_HTTPS = /^https:\/\//i;
  var utf8 = typeof TextEncoder === 'function' ? new TextEncoder() : null;
  function askable(url) {
    if (typeof url !== 'string' || url.length > IMG_URL_MAX || (utf8 && utf8.encode(url).length > IMG_URL_MAX)) return false;
    if (!IMG_HTTPS.test(url)) return false;
    try { return new URL(url).protocol === 'https:'; } catch (e) { return false; }
  }
  function mappedPath(images, imgBase, url) {
    if (!imgBase || !images || !askable(url) || !hasOwn.call(images, url)) return null;
    var v = images[url];
    if (typeof v !== 'string' || v.slice(0, imgBase.length) !== imgBase || !IMG_N.test(v.slice(imgBase.length))) return null;
    return v;
  }

  // What the page asks for (docs/trackers.md, "The page"): by itself
  // (auto), the unmapped URLs with no entry in failed; on a click, every
  // one but those failed for good (final), which is also what the control
  // counts. failed is looked up only as an own property.
  function imagesToAsk(unmapped, failed, auto) {
    var f = failed !== null && typeof failed === 'object' ? failed : {};
    return (unmapped || []).filter(function (u) {
      if (!hasOwn.call(f, u)) return true;
      return !auto && f[u] !== 'final';
    });
  }
  function imagesLabel(n) {
    return n === 1 ? 'Load 1 image' : 'Load ' + n + ' images';
  }
  // keepFinal is next, the generation's maps as an answer gives them, with
  // every final failure prev knew of that next neither maps nor names: a
  // URL answered final unrecorded (not in the frame's content) is in only
  // the answer to the request that asked for it, and stays final for the
  // generation. Own properties only.
  function keepFinal(prev, next, images) {
    var out = {}, p = prev !== null && typeof prev === 'object' ? prev : {};
    var n = next !== null && typeof next === 'object' ? next : {};
    var im = images !== null && typeof images === 'object' ? images : {};
    Object.keys(n).forEach(function (u) { out[u] = n[u]; });
    Object.keys(p).forEach(function (u) {
      if (p[u] === 'final' && !hasOwn.call(n, u) && !hasOwn.call(im, u)) out[u] = 'final';
    });
    return out;
  }
  // imageBatches splits urls into POST bodies' worth: at most 100 URLs and
  // 60 KiB a batch (the server takes 100 and 64 KiB a body), the bytes
  // those of the whole request, envelope (its other fields, at their
  // largest) included.
  var BATCH_URLS = 100, BATCH_BYTES = 60 * 1024;
  function imageBatches(urls, envelope) {
    var size = function (s) { return utf8 ? utf8.encode(s).length : s.length * 3; };
    var env = {}, e = envelope !== null && typeof envelope === 'object' ? envelope : {};
    Object.keys(e).forEach(function (k) { env[k] = e[k]; });
    env.urls = [];
    var empty = size(JSON.stringify(env));
    var out = [], cur = [], bytes = empty;
    (urls || []).forEach(function (u) {
      var n = size(JSON.stringify(u)) + 1;
      if (cur.length && (cur.length >= BATCH_URLS || bytes + n > BATCH_BYTES)) {
        out.push(cur);
        cur = [];
        bytes = empty;
      }
      cur.push(u);
      bytes += n;
    });
    if (cur.length) out.push(cur);
    return out;
  }

  // appLink: does a link's URL go to the app itself (origin, the page's
  // data-origin: the desk's, a client's, or on the phone the listener's)?
  // The frame keeps allow-same-origin, so a link's initiator is the app,
  // and the tab it opens is a same-origin navigation with the session
  // cookie: a click would run any GET route as the user. No mail has a
  // reason to link there. Compared after URL parsing (case, userinfo,
  // percent-encoded hosts, tabs, newlines and default ports are the
  // parser's), with trailing dots dropped, so no spelling of the origin
  // passes for another.
  function appLink(raw, origin) {
    var u, o;
    try { u = new URL(String(raw).trim()); o = new URL(origin); } catch (e) { return false; }
    // (The parser leaves port empty for the scheme's default.)
    var key = function (x) {
      return x.protocol + '//' + normHost(x.hostname) + ':' + x.port;
    };
    return key(u) === key(o);
  }

  // ---- pure: the trackers table (web/static/trackers.js) ---------------------
  // docs/trackers.md. The table is ours, but it is checked as strictly as
  // input: a malformed entry would otherwise widen what a host match takes,
  // or put an unexpected string into the app document as a name. Nothing
  // renders without a table that passes (assemble throws).
  //
  // A host entry matches the host itself and any subdomain; '#' is any run
  // of digits, none included (HubSpot's and Kit's numbered families). Hosts
  // are compared lowercased with trailing dots dropped.
  var TRACKER_LIMITS = { sources: 2000, pixels: 512, redirectors: 256, strip: 64, unwrap: 64 };
  // At least two labels, a letters-only last one, at most one '#'.
  var TRACKER_HOST = /^(?=.{4,253}$)(?!.*#.*#)(?:[a-z0-9#](?:[a-z0-9#-]{0,61}[a-z0-9#])?\.)+[a-z]{2,63}$/;
  var TRACKER_NAME = /^[A-Za-z0-9](?:[A-Za-z0-9 .&'+-]{0,38}[A-Za-z0-9.])?$/;
  // Link rules (docs/trackers.md step 3). A query parameter's name as
  // trackeval prints one; a strip entry may end in one '*', a prefix. An
  // unwrap rule's 'after' is a fixed path of whole segments, none a dot
  // segment.
  var TRACKER_PARAM = /^[A-Za-z][A-Za-z0-9_.-]{0,39}$/;
  var TRACKER_STRIP = /^[A-Za-z][A-Za-z0-9_.-]{0,39}\*?$/;
  var TRACKER_AFTER = /^\/(?:[A-Za-z0-9_~-][A-Za-z0-9_.~-]{0,62}\/){1,8}$/;

  function plainObject(v) {
    return v !== null && typeof v === 'object' && Object.getPrototypeOf(v) === Object.prototype;
  }
  function onlyKeys(o, keys, what) {
    Object.keys(o).forEach(function (k) {
      if (keys.indexOf(k) < 0) throw new Error('trackers.js: unknown key ' + JSON.stringify(k) + ' in ' + what);
    });
  }
  function hostRule(h, what, seen) {
    // A label that is only '#' could match an empty one.
    if (typeof h !== 'string' || !TRACKER_HOST.test(h) || h.split('.').indexOf('#') >= 0) throw new Error('trackers.js: bad host in ' + what + ': ' + JSON.stringify(h));
    if (seen[h]) throw new Error('trackers.js: ' + h + ' twice in ' + what);
    seen[h] = true;
    return new RegExp('(?:^|\\.)' + h.replace(/\./g, '\\.').replace('#', '[0-9]*') + '$');
  }
  // By index: /\.+$/ retries at every dot of a run inside the name, and
  // the parser takes a host of any number of empty labels.
  function normHost(h) {
    h = String(h).toLowerCase();
    var end = h.length;
    while (end > 0 && h.charCodeAt(end - 1) === 0x2e) end--;
    return h.slice(0, end);
  }

  // checkTrackers validates the table (Pneu.trackers) and returns its
  // compiled form, frozen: pixel(host) is the longest matching pixel
  // entry as {name, drop} (of two as long, a drop entry), or null;
  // redirector(host) whether a redirector entry matches; strip(name)
  // whether a query parameter of that name goes (an entry is the name, or
  // a prefix ending in '*'; case-sensitive, compared undecoded); unwrap(host)
  // the longest matching unwrap rule, {host, param} or {host, after}, or
  // null. Throws on anything but exactly the shape trackers.js has, and on
  // a table that would drop nothing or label no redirector: an emptied
  // table must not pass for one. internal/imgproxy's ParseTable accepts
  // exactly the same tables (testdata/trackers/vectors.json).
  function checkTrackers(t) {
    if (!plainObject(t)) throw new Error('trackers.js: no table');
    var keys = ['sources', 'pixels', 'redirectors', 'strip', 'unwrap'];
    onlyKeys(t, keys, 'the table');
    keys.forEach(function (k) {
      if (!(k in t)) throw new Error('trackers.js: no ' + k);
    });
    if (typeof t.sources !== 'string' || !t.sources || t.sources.length > TRACKER_LIMITS.sources) throw new Error('trackers.js: bad sources');
    ['pixels', 'redirectors', 'strip', 'unwrap'].forEach(function (k) {
      if (!Array.isArray(t[k]) || t[k].length > (TRACKER_LIMITS[k] || 0)) throw new Error('trackers.js: bad ' + k);
    });
    var pixelSeen = Object.create(null), redirSeen = Object.create(null);
    var pixels = t.pixels.map(function (p, i) {
      var what = 'pixels[' + i + ']';
      if (!plainObject(p)) throw new Error('trackers.js: ' + what + ' is not an object');
      onlyKeys(p, ['host', 'name', 'drop'], what);
      if (typeof p.name !== 'string' || !TRACKER_NAME.test(p.name)) throw new Error('trackers.js: bad name in ' + what);
      if ('drop' in p && p.drop !== true) throw new Error('trackers.js: drop in ' + what + ' is not true');
      return { re: hostRule(p.host, what, pixelSeen), len: p.host.length, hit: Object.freeze({ name: p.name, drop: p.drop === true }) };
    });
    var redirs = t.redirectors.map(function (h, i) { return hostRule(h, 'redirectors[' + i + ']', redirSeen); });
    if (!pixels.some(function (p) { return p.hit.drop; })) throw new Error('trackers.js: no drop entry in pixels');
    if (!redirs.length) throw new Error('trackers.js: no redirectors');
    var stripSeen = Object.create(null), stripExact = Object.create(null), stripPrefixes = [];
    t.strip.forEach(function (s, i) {
      if (typeof s !== 'string' || !TRACKER_STRIP.test(s)) throw new Error('trackers.js: bad strip[' + i + ']: ' + JSON.stringify(s));
      if (stripSeen[s]) throw new Error('trackers.js: ' + s + ' twice in strip');
      stripSeen[s] = true;
      if (s.slice(-1) === '*') stripPrefixes.push(s.slice(0, -1));
      else stripExact[s] = true;
    });
    var unwrapSeen = Object.create(null);
    var unwraps = t.unwrap.map(function (u, i) {
      var what = 'unwrap[' + i + ']';
      if (!plainObject(u)) throw new Error('trackers.js: ' + what + ' is not an object');
      onlyKeys(u, ['host', 'param', 'after'], what);
      if (('param' in u) === ('after' in u)) throw new Error('trackers.js: ' + what + ' needs one of param and after');
      if ('param' in u && (typeof u.param !== 'string' || !TRACKER_PARAM.test(u.param))) throw new Error('trackers.js: bad param in ' + what);
      if ('after' in u && (typeof u.after !== 'string' || !TRACKER_AFTER.test(u.after))) throw new Error('trackers.js: bad after in ' + what);
      var rule = 'param' in u ? { host: u.host, param: u.param } : { host: u.host, after: u.after };
      return { re: hostRule(u.host, what, unwrapSeen), len: u.host.length, rule: Object.freeze(rule) };
    });
    return Object.freeze({
      sources: t.sources,
      pixel: function (host) {
        var h = normHost(host), best = null;
        for (var i = 0; i < pixels.length; i++) {
          var p = pixels[i];
          if (!p.re.test(h)) continue;
          if (!best || p.len > best.len || (p.len === best.len && p.hit.drop && !best.hit.drop)) best = p;
        }
        return best ? best.hit : null;
      },
      redirector: function (host) {
        var h = normHost(host);
        return redirs.some(function (re) { return re.test(h); });
      },
      strip: function (name) {
        name = String(name);
        return stripExact[name] === true || stripPrefixes.some(function (p) { return name.slice(0, p.length) === p; });
      },
      unwrap: function (host) {
        var h = normHost(host), best = null;
        unwraps.forEach(function (u) {
          if (u.re.test(h) && (!best || u.len > best.len)) best = u;
        });
        return best ? best.rule : null;
      },
    });
  }

  // cleanLink(raw, rules, ok) → { url, stripped: [names], unwrapped: host | null }
  // docs/trackers.md step 3. rules is checkTrackers's table; ok(url) is the
  // consumer's own check of a link (the frame's LINK_OK and appLink, or
  // declaredAction's stricter one). url === raw, byte for byte, when
  // nothing applies or anything fails. The order is fixed:
  //   1. unwrap, at most twice: a rule for the link's host takes its one
  //      parameter ('param', the query's only pair of that exact name) or
  //      the path segment after its prefix ('after'), percent-decoded once
  //      (never twice, '+' left alone), which must be an absolute http(s)
  //      URL with no control character or space that the parser takes and
  //      ok passes. A rule whose host matches but whose candidate fails
  //      any of that leaves the link wholly as written, stripping included.
  //      A rule whose parameter or prefix isn't there doesn't apply.
  //   2. strip the final URL's query by text: split on '&', drop the pairs
  //      whose undecoded name strip lists, join the rest byte for byte (a
  //      URLSearchParams round trip re-encodes what stays and breaks signed
  //      URLs); an emptied query loses its '?'; the fragment is never read.
  //   3. recheck the result with ok, or keep raw.
  // The host is the URL parser's (the renderer's own); path and query are
  // the text as written, so only http(s) links with no character the
  // parser would drop or encode are cleaned. unwrapped is the first rule's
  // host entry.
  var LINK_HTTP = /^https?:\/\//i;
  var LINK_BAD = /[\u0000- \u007f-\u009f\s]/;
  function linkParts(s) {
    // Authority after the scheme's slashes (the parser skips any run of
    // them), up to the first '/', '\', '?' or '#', as the parser ends it.
    var at = s.indexOf(':') + 1;
    while (at < s.length && (s[at] === '/' || s[at] === '\\')) at++;
    var end = s.slice(at).search(/[\/\\?#]/);
    var pathAt = end < 0 ? s.length : at + end;
    var hash = s.indexOf('#', pathAt);
    if (hash < 0) hash = s.length;
    var q = s.indexOf('?', pathAt);
    if (q < 0 || q > hash) q = -1;
    return { pathAt: pathAt, path: s.slice(pathAt, q < 0 ? hash : q), q: q, query: q < 0 ? null : s.slice(q + 1, hash), hash: hash };
  }
  function unwrapOnce(s, rule, ok) {
    var p = linkParts(s), value;
    if (rule.param !== undefined) {
      if (p.query === null) return null;
      var hits = p.query.split('&').filter(function (pair) {
        var eq = pair.indexOf('=');
        return (eq < 0 ? pair : pair.slice(0, eq)) === rule.param;
      });
      if (!hits.length) return null;
      if (hits.length > 1) return false;
      var eq = hits[0].indexOf('=');
      value = eq < 0 ? '' : hits[0].slice(eq + 1);
    } else {
      if (p.path.slice(0, rule.after.length) !== rule.after) return null;
      value = p.path.slice(rule.after.length).split(/[\/\\]/)[0];
    }
    var target;
    try { target = decodeURIComponent(value); } catch (e) { return false; }
    if (!LINK_HTTP.test(target) || LINK_BAD.test(target)) return false;
    var u;
    try { u = new URL(target); } catch (e) { return false; }
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return false;
    return ok(target) ? target : false;
  }
  function cleanLink(raw, rules, ok) {
    var none = { url: raw, stripped: [], unwrapped: null };
    if (typeof raw !== 'string' || !rules) return none;
    // What the parser trims, and nothing it would drop or encode inside.
    // The trim is two scans: an end-anchored class run retries at every
    // character of a run inside, quadratic on the sender's text.
    var from = 0, to = raw.length;
    while (from < to && raw.charCodeAt(from) <= 0x20) from++;
    while (to > from && raw.charCodeAt(to - 1) <= 0x20) to--;
    var s = raw.slice(from, to);
    if (!LINK_HTTP.test(s) || LINK_BAD.test(s)) return none;
    var unwrapped = null;
    for (var level = 0; level < 2; level++) {
      var u;
      try { u = new URL(s); } catch (e) { return none; }
      var rule = rules.unwrap(u.hostname);
      if (!rule) break;
      var next = unwrapOnce(s, rule, ok);
      if (next === false) return none;
      if (next === null) break;
      if (!unwrapped) unwrapped = rule.host;
      s = next;
    }
    var stripped = [], p = linkParts(s);
    if (p.query !== null) {
      var kept = p.query.split('&').filter(function (pair) {
        var eq = pair.indexOf('='), name = eq < 0 ? pair : pair.slice(0, eq);
        if (!rules.strip(name)) return true;
        stripped.push(name);
        return false;
      });
      if (stripped.length) {
        var q = kept.join('&');
        s = s.slice(0, p.q) + (q ? '?' + q : '') + s.slice(p.hash);
      }
    }
    if (!unwrapped && !stripped.length) return none;
    if (!ok(s)) return none;
    return { url: s, stripped: stripped, unwrapped: unwrapped };
  }

  // trackersFromSource reads trackers.js's text as node and the Go side
  // do: first line exactly 'Pneu.trackers =', last line ';', strict JSON
  // between. Throws if it isn't.
  var TRACKERS_FIRST = 'Pneu.trackers =';
  function trackersFromSource(text) {
    var s = String(text);
    if (/\r/.test(s)) throw new Error('trackers.js: CR in the file');
    var lines = s.replace(/\n$/, '').split('\n');
    if (lines.length < 3 || lines[0] !== TRACKERS_FIRST || lines[lines.length - 1] !== ';') throw new Error('trackers.js: framing');
    return JSON.parse(lines.slice(1, -1).join('\n'));
  }

  // blockedList is what the chip shows of a message's dropped images
  // (drops: one {host, name} per image URL, in the order found): named
  // services first, one entry per name, then unnamed hosts, one per host;
  // at most BLOCKED_MAX entries, more the number past that, named the
  // number of named services in all (the chip's line counts those past
  // what it shows). An entry is {name (trackers.js's, or null), hosts (at
  // most BLOCKED_HOSTS of them), hostsMore, images}.
  var BLOCKED_MAX = 8, BLOCKED_HOSTS = 3;
  function blockedList(drops) {
    var named = [], unnamed = [], by = Object.create(null);
    drops.forEach(function (d) {
      var k = d.name ? 'n ' + d.name : 'h ' + d.host;
      var e = by[k];
      if (!e) {
        e = by[k] = { name: d.name || null, hosts: [], hostsMore: 0, images: 0 };
        (d.name ? named : unnamed).push(e);
      }
      e.images++;
      if (e.hosts.indexOf(d.host) >= 0) return;
      if (e.hosts.length < BLOCKED_HOSTS) e.hosts.push(d.host);
      else if (!(by['x ' + k + ' ' + d.host])) {
        by['x ' + k + ' ' + d.host] = true;
        e.hostsMore++;
      }
    });
    var all = named.concat(unnamed);
    return { blocked: all.slice(0, BLOCKED_MAX), more: Math.max(0, all.length - BLOCKED_MAX), named: named.length };
  }

  // ---- pure: scans of the sender's attributes and CSS -----------------------
  //
  // Each runs synchronously in the app document over text the sender wrote,
  // of any length, so each is linear in it: no X+$ that retries at every
  // character of a run, no two quantifiers that meet over the same
  // characters, and no run rescanned from each start inside it.

  var hasOwn = Object.prototype.hasOwnProperty;
  var SPACE = /\s/;
  function skipSpace(s, i) {
    while (i < s.length && SPACE.test(s.charAt(i))) i++;
    return i;
  }
  // w (lowercase ASCII) at s[i], ASCII letters in either case, as a
  // non-unicode /i compares: no other character folds to ASCII there.
  function wordAt(s, i, w) {
    for (var k = 0; k < w.length; k++) {
      var c = s.charCodeAt(i + k), x = w.charCodeAt(k);
      if (c !== x && !(x >= 0x61 && x <= 0x7a && c === x - 0x20)) return false;
    }
    return true;
  }
  // HTML's ASCII whitespace off both ends.
  function htmlTrim(s) {
    var a = 0, b = s.length;
    var sp = function (c) { return c === 9 || c === 10 || c === 12 || c === 13 || c === 32; };
    while (a < b && sp(s.charCodeAt(a))) a++;
    while (b > a && sp(s.charCodeAt(b - 1))) b--;
    return s.slice(a, b);
  }

  // A width or height attribute in px, or null when absent or not a plain
  // length. The language of /^\s*(\d*\.?\d+)\s*(?:px)?\s*$/i, trimmed first
  // (trim's set is \s's) so that no two quantifiers meet.
  var LEN_ATTR = /^(\d+(?:\.\d+)?|\.\d+)(?:\s*px)?$/i;
  function attrLength(v) {
    var m = LEN_ATTR.exec(String(v || '').trim());
    return m ? parseFloat(m[1]) : null;
  }
  // A declared CSS length in px, as CSSOM serialises it (0 as 0px), or
  // null. The language of /^(\d*\.?\d+)px$/, in LEN_ATTR's disjoint
  // alternatives: that one's two optional runs of digits met over the same
  // characters, quadratic on a width of many digits before a var().
  var LEN_CSS = /^(\d+(?:\.\d+)?|\.\d+)px$/;
  function cssLength(v) {
    var m = LEN_CSS.exec(v || '');
    return m ? parseFloat(m[1]) : null;
  }

  // attribution: does a line end the way an attribution line does ("…
  // wrote:", "… a écrit :", "… schrieb …:")? The language of
  //   /(?:wrote|[ée]crit|schrieb[^:]*|escribi[óo]|scritto|schreef|escreveu)\s*:$/i
  // without its two runs over the same whitespace (schrieb's [^:]* and
  // \s*), which were cubic in a line: the final ':' by index, schrieb in
  // what follows the colon before it, the other words at the end of what
  // is left with its whitespace trimmed by index.
  var ATTRIBUTION_END = /(?:wrote|[ée]crit|escribi[óo]|scritto|schreef|escreveu)$/i;
  var SCHRIEB = /schrieb/i;
  function attribution(t) {
    t = String(t);
    if (t.charCodeAt(t.length - 1) !== 0x3a) return false;
    var head = t.slice(0, -1);
    if (SCHRIEB.test(head.slice(head.lastIndexOf(':') + 1))) return true;
    var end = head.length;
    while (end > 0 && SPACE.test(head.charAt(end - 1))) end--;
    return ATTRIBUTION_END.test(head.slice(0, end));
  }

  // cid:X → part URL, null for a cid with no part, undefined for not-a-cid.
  // The scheme is case-insensitive (15's CID:); the id is RFC 2392
  // URL-encoded, so try it raw and decoded.
  var CID = /^cid:\s*<?([^>\s]*)>?$/i;
  function cidTarget(raw, cids) {
    var m = CID.exec(String(raw).trim());
    if (!m) return undefined;
    var id = m[1], dec = id;
    try { dec = decodeURIComponent(id); } catch (e) { /* keep raw */ }
    if (hasOwn.call(cids, id)) return cids[id];
    if (hasOwn.call(cids, dec)) return cids[dec];
    return null;
  }

  // Minimal srcset tokenizer: a candidate is a URL (a run of non-space,
  // data: URLs included) plus descriptors up to the next comma.
  function parseSrcset(s) {
    var out = [], i = 0, n = s.length;
    while (i < n) {
      while (i < n && /[\s,]/.test(s[i])) i++;
      if (i >= n) break;
      var start = i;
      while (i < n && !/\s/.test(s[i])) i++;
      var url = s.slice(start, i), desc = '', end = url.length;
      while (end > 0 && url.charCodeAt(end - 1) === 0x2c) end--;
      if (end < url.length) {
        url = url.slice(0, end);
      } else {
        var d = i;
        while (i < n && s[i] !== ',') i++;
        desc = s.slice(d, i).trim();
      }
      out.push({ url: url, desc: desc });
    }
    return out;
  }

  // cid: inside CSS url(): rewrite to the part, or to none. A miss only
  // means a broken image (CSP never allows cid:). Exactly what
  //   css.replace(/url\(\s*(['"]?)\s*cid:([^'")\s]*)\s*\1\s*\)/gi, …)
  // replaced, by hand: that rescanned the id from every url(cid: inside it.
  // A match at a url( is unique (each run is maximal), and every url(cid:
  // whose id starts inside one run ends with it, so the run and the space
  // after it are scanned once.
  function rewriteCssCids(css, ctx) {
    var n = css.length, out = '', done = 0, i = 0;
    var runFrom = -1, runEnd = -1, tailOf = -1, tail = -1;
    while (i < n) {
      if (!wordAt(css, i, 'url(')) { i++; continue; }
      var j = skipSpace(css, i + 4), q = css.charAt(j);
      if (q === '"' || q === "'") j = skipSpace(css, j + 1);
      else q = '';
      if (!wordAt(css, j, 'cid:')) { i++; continue; }
      j += 4;
      if (j < runFrom || j > runEnd) {
        for (runFrom = runEnd = j; runEnd < n && !/['")\s]/.test(css.charAt(runEnd));) runEnd++;
      }
      if (tailOf !== runEnd) {
        tailOf = runEnd;
        tail = skipSpace(css, runEnd);
      }
      var k = tail;
      if (q) {
        if (css.charAt(k) !== q) { i++; continue; }
        k = skipSpace(css, k + 1);
      }
      if (css.charAt(k) !== ')') { i++; continue; }
      var t = cidTarget('cid:' + css.slice(j, runEnd), ctx.cids);
      out += css.slice(done, i) + (t ? 'url("' + String(t).replace(/["\\\n]/g, '') + '")' : 'none');
      done = i = k + 1;
    }
    return done ? out + css.slice(done) : css;
  }

  if (typeof module === 'object' && module.exports) {
    var nodeTable = null;
    module.exports = {
      cspFor: cspFor, partBaseFor: partBaseFor, appLink: appLink, cleanLink: cleanLink,
      checkTrackers: checkTrackers, trackersFromSource: trackersFromSource, blockedList: blockedList,
      htmlTrim: htmlTrim, attrLength: attrLength, cssLength: cssLength, attribution: attribution,
      cidTarget: cidTarget, parseSrcset: parseSrcset, rewriteCssCids: rewriteCssCids,
      imgBaseFor: imgBaseFor, imgBaseOf: imgBaseOf, mappedPath: mappedPath, askable: askable,
      imagesToAsk: imagesToAsk, imagesLabel: imagesLabel, imageBatches: imageBatches, keepFinal: keepFinal,
      cssImageStrings: cssImageStrings,
      // The shipped table, read and checked once (node only: tests, and
      // actions.js's redirector under node).
      shippedTrackers: function () {
        if (!nodeTable) {
          var file = require('path').join(__dirname, 'trackers.js');
          nodeTable = checkTrackers(trackersFromSource(require('fs').readFileSync(file, 'utf8')));
        }
        return nodeTable;
      },
    };
    return;
  }

  // ---- DOM --------------------------------------------------------------------

  var Pneu = (global.Pneu = global.Pneu || {});

  var SANDBOX = 'allow-same-origin allow-popups allow-popups-to-escape-sandbox';
  var MAX_HEIGHT = 60000; // stops a vh-driven layout from growing the frame forever

  var PURIFY_CONFIG = {
    // Keep <html>/<head>/<body> so head <style> survives (16) — marketing mail
    // is built on it. RETURN_DOM hands back the <html> element of DOMPurify's
    // DOMParser document: no browsing context, so nothing in it fetches or
    // runs while we post-process.
    WHOLE_DOCUMENT: true,
    RETURN_DOM: true,
    FORBID_TAGS: [
      'meta', // refresh navigation, a competing CSP, set-cookie, referrer (06)
      'base', // href re-roots relative URLs at a tracker, target=_top (07)
      'link', // stylesheet/preload/prefetch/dns-prefetch/preconnect/icon (09, 24)
      'form', // phishing forms (08); the sandbox also lacks allow-forms
      // Form controls survive without a <form> in DOMPurify's default list; a
      // mail has no use for them, and a password box is the phishing surface
      // (08, 27). The text around them stays (KEEP_CONTENT).
      'input', 'button', 'textarea', 'select', 'option', 'optgroup', 'datalist', 'output',
      // Content that is never rendered but parses differently depending on
      // scripting (21) or hosts a declarative shadow root (22).
      'template', 'noscript',
    ],
    // Not in DOMPurify's default allowlist today; named so an upstream change
    // can't quietly admit beacons (25).
    FORBID_ATTR: ['ping', 'attributionsrc'],
    // DOMPurify's default minus tel/callto/sms/ftp/xmpp/matrix: links may only
    // be http(s)/mailto (enforced again below), images http(s)/cid (data: for
    // images is DATA_URI_TAGS, separate). Relative and fragment URLs still
    // match here and are handled in post-processing.
    ALLOWED_URI_REGEXP: /^(?:(?:https?|mailto|cid):|[^a-z]|[a-z+.\-]+(?:[^a-z+.\-:]|$))/i,
    ALLOW_DATA_ATTR: false,
    // SANITIZE_DOM (default on) strips name/id values that clobber document
    // properties (33); left at its default deliberately.
  };

  // Read through prototype getters so named elements in a message can never
  // shadow what the parent reads (33). Same-origin frames give us their
  // objects; the parent realm's getters work on them.
  function getter(proto, name) {
    return Object.getOwnPropertyDescriptor(proto, name).get;
  }
  var docElement = getter(Document.prototype, 'documentElement');
  var docBody = getter(Document.prototype, 'body');
  var scrollHeight = getter(Element.prototype, 'scrollHeight');
  var clientHeight = getter(Element.prototype, 'clientHeight');
  var qsa = Element.prototype.querySelectorAll;
  var rect = Element.prototype.getBoundingClientRect;
  var getAttr = Element.prototype.getAttribute;
  var setAttr = Element.prototype.setAttribute;
  var removeAttr = Element.prototype.removeAttribute;
  var removeEl = Element.prototype.remove;
  var parentEl = getter(Node.prototype, 'parentElement');
  var htmlStyle = getter(HTMLElement.prototype, 'style');
  var attrsOf = getter(Element.prototype, 'attributes');
  var firstChildEl = getter(Element.prototype, 'firstElementChild');

  function all(root, selector) {
    return Array.prototype.slice.call(qsa.call(root, selector));
  }
  // all() plus the root itself: <html style> and <html background> are
  // attributes like any other (39).
  var matches = Element.prototype.matches;
  function allSelf(root, selector) {
    return (matches.call(root, selector) ? [root] : []).concat(all(root, selector));
  }

  // Hosts no mail image may name: IP literals of any range, and localhost.
  // The URL parser has already canonicalised 0x7f.1, 2130706433 and friends
  // to dotted quads, and IPv6 to [..].
  function localHost(h) {
    h = String(h).toLowerCase().replace(/\.$/, '');
    return h === 'localhost' || /\.localhost$/.test(h) || h.charAt(0) === '[' ||
      /^\d+\.\d+\.\d+\.\d+$/.test(h);
  }

  // The trackers table (trackers.js, loaded first), checked once. Without
  // a valid one nothing renders: assemble throws TRACKERS_ERROR.
  var TRACKERS = null, TRACKERS_ERROR = null;
  try { TRACKERS = checkTrackers(Pneu.trackers); } catch (e) { TRACKERS_ERROR = e; }
  // actions.js's redirector and declaredAction read the same compiled
  // table, and the latter cleans with the same function.
  Pneu.trackerRules = TRACKERS;
  Pneu.cleanLink = cleanLink;

  // Read-receipt tools: a pixel entry with drop serves nothing but open
  // pixels, so every image from it goes (38) and none of it is ever
  // content. Bulk senders' content hosts are labels only (no drop): the
  // same hosts carry the logos, and blocking them breaks the mail. So are
  // tools whose pixel sits on a path of their main domain (Mailtrack's
  // mailtrack.io/trace, Saleshandy, Polymail, ContactMonkey, NetHunt): a
  // host rule would take their signature logos too.
  function receiptHost(h) {
    var p = TRACKERS.pixel(h);
    return !!(p && p.drop);
  }

  // dropped records a receipt pixel postProcess removes (assemble's
  // trackers and blocked): by host (receiptHost) or by shape (invisible).
  // url is the image's URL as resolved, so an image checked in several
  // passes (src, then the attribute walk, then CSS) counts once.
  function dropped(ctx, host, why, url) {
    host = normHost(host);
    var p = TRACKERS.pixel(host);
    var t = { host: host, why: why, name: p ? p.name : null };
    ctx.trackers.push(t);
    if (!ctx.dropURLs[url]) {
      ctx.dropURLs[url] = true;
      ctx.drops.push(t);
    }
  }

  // Classifies an image-ish URL: returns the URL to keep, or null to drop it.
  //   cid:        → mapped part URL, or drop
  //   data:       → keep (img-src data:; 29)
  //   same origin → drop unless it is one of this message's part URLs, under
  //                 partBase. Mail has no business loading app URLs, so
  //                 /status or /events would otherwise fire as GETs (30, 35).
  //                 Relative URLs resolve against the app page (about:srcdoc
  //                 inherits its base), so they land here too (07).
  //   loopback, LAN, localhost → drop (36, 37): IP literals of any range,
  //                 localhost and *.localhost (pneu on other ports too).
  //   receipt tracker host → drop (38), in every place a URL is checked:
  //                 src, srcset, poster, background, CSS url(). Recorded
  //                 (dropped) only with asImage, where the URL would have
  //                 loaded as an image: anywhere else the attribute goes
  //                 silently, so a <div src> makes no blocked pixel.
  //   remote      → keep, as written; the last pass (mapImages) rewrites
  //                 it to its /img path if the map holds it, and CSP
  //                 refuses it otherwise (14). srcset candidates are
  //                 handled by the caller.
  function imageURL(raw, ctx, asImage) {
    var c = classifyImage(raw, ctx);
    if (c.receipt && asImage) dropped(ctx, c.receipt.hostname, 'host', c.receipt.href);
    return c.v;
  }
  // classifyImage is imageURL without the record: {v} the URL to keep or
  // null, and receipt, the parsed URL when it was refused for its host.
  function classifyImage(raw, ctx) {
    var t = cidTarget(raw, ctx.cids);
    if (t === null) return { v: null };
    var v = t !== undefined ? String(t) : String(raw).trim();
    if (t === undefined && /^data:/i.test(v)) return { v: v };
    var u;
    try { u = new URL(v, ctx.base); } catch (e) { return { v: null }; }
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return { v: null };
    if (u.origin === ctx.origin) {
      var mine = t !== undefined || ctx.parts[u.href];
      return { v: mine && ctx.partBase && u.pathname.indexOf(ctx.partBase) === 0 ? v : null };
    }
    if (localHost(u.hostname)) return { v: null };
    if (receiptHost(u.hostname)) return { v: null, receipt: u };
    return { v: v };
  }

  // imageAttr: whether attribute name on el loads its URL as an image
  // (imageURL's asImage). srcset is pictureSource's or an img's. Only the
  // elements HTML's rendering maps background onto draw one.
  var SVG_NS = 'http://www.w3.org/2000/svg';
  var BACKGROUND_DRAWN = { body: 1, table: 1, thead: 1, tbody: 1, tfoot: 1, tr: 1, td: 1, th: 1 };
  function imageAttr(el, name) {
    var n = localOf.call(el), ns = nsOf.call(el);
    if (name === 'src') return n === 'img' && ns === HTML_NS;
    if (name === 'poster') return n === 'video' && ns === HTML_NS;
    if (name === 'background') return ns === HTML_NS && hasOwn.call(BACKGROUND_DRAWN, n);
    if (name === 'href' || name === 'xlink:href') return n === 'image' && ns === SVG_NS;
    return false;
  }
  // pictureSource: a <source> its <picture>'s image is chosen from, which
  // takes an image beside it: a picture with no <img> loads nothing.
  // withImage caches that per picture for one walk that removes no image,
  // so a picture's thousand sources don't each look over its children.
  function pictureSource(el, withImage) {
    var p = parentEl.call(el);
    if (localOf.call(el) !== 'source' || nsOf.call(el) !== HTML_NS || !p || localOf.call(p) !== 'picture') return false;
    if (!withImage.has(p)) withImage.set(p, all(p, ':scope > img').length > 0);
    return withImage.get(p);
  }

  function isRemote(url, ctx) {
    if (!url || /^(data|cid):/i.test(url)) return false;
    try { return new URL(url, ctx.base).origin !== ctx.origin; } catch (e) { return false; }
  }

  // cssImageStrings: the string tokens of a serialised CSS value that load
  // as an image, as [start, end) offsets of each whole token, quotes
  // included: the argument of url(), and a candidate of image-set() or
  // -webkit-image-set() (url()'s inside one too), with the text between
  // its quotes, undecoded, as the third. Any other string is
  // text (content: "…") or not an image (type("image/png")). One pass, no
  // expression: a function's name is the identifier run before its "(",
  // read back once, and those runs don't overlap.
  function cssImageStrings(v) {
    var out = [], stack = [], n = v.length, i = 0;
    var ident = function (c) {
      return c === '-' || c === '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c > '\x7f';
    };
    while (i < n) {
      var c = v.charAt(i);
      if (c === '"' || c === "'") {
        var j = i + 1;
        while (j < n && v.charAt(j) !== c) j += v.charAt(j) === '\\' ? 2 : 1;
        var end = Math.min(j + 1, n), top = stack.length ? stack[stack.length - 1] : '';
        if (top === 'url' || top === 'image-set' || top === '-webkit-image-set') out.push([i, end, v.slice(i + 1, Math.min(j, n))]);
        i = end;
      } else if (c === '(') {
        var k = i;
        while (k > 0 && ident(v.charAt(k - 1))) k--;
        stack.push(v.slice(k, i).toLowerCase());
        i++;
      } else if (c === ')') {
        stack.pop();
        i++;
      } else {
        i += c === '\\' ? 2 : 1;
      }
    }
    return out;
  }

  // CSS URL filter (35, 36). DOMPurify does not parse CSS and a regex can't
  // see through escapes (\75 rl(), so the browser's own CSS parser does it:
  // style attributes through the inert element's CSSStyleDeclaration, <style>
  // blocks through a constructed CSSStyleSheet (which never fetches and
  // ignores @import). Each declaration whose value fetches is checked with
  // imageURL; a failing one is removed whole.
  //
  // Values come back serialised: url("…") always quoted, escapes decoded.
  // Except where a substitution is involved: a value using var()/attr()/
  // env() is stored as raw tokens, escapes and fallbacks included (so a
  // backslash marks one too), and its URL is only assembled at
  // computed-value time. Such a value goes if it looks like it could fetch
  // at all (39).
  var CSS_FETCHES = /url\(|image-set\(|image\(|src\(|cross-fade\(/i;
  var CSS_OPAQUE = /var\(|attr\(|env\(|\\/i;
  var CSS_STRING = /"((?:[^"\\]|\\[\s\S])*)"|'((?:[^'\\]|\\[\s\S])*)'/g;
  // A custom property keeps its value as raw tokens too, and fetches only
  // once var() puts it somewhere, where this filter no longer sees a URL
  // (39). Both go on this broader test.
  var CSS_MAY_FETCH = /url|image|src|fade|\\/i;
  // A CSS string's text, its escapes decoded.
  function cssUnescape(s) {
    return s.replace(/\\([0-9a-f]{1,6})\s?/gi, function (_, hex) {
      var cp = parseInt(hex, 16);
      return cp > 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : '�';
    }).replace(/\\([\s\S])/g, '$1');
  }
  function cssValueOK(value, ctx) {
    if (CSS_OPAQUE.test(value)) return !CSS_MAY_FETCH.test(value);
    if (!CSS_FETCHES.test(value)) return true;
    if (/url\(\s*[^"\s]/i.test(value)) return false; // unquoted: custom-property token soup
    CSS_STRING.lastIndex = 0;
    for (var m; (m = CSS_STRING.exec(value));) {
      if (imageURL(cssUnescape(m[1] !== undefined ? m[1] : m[2]), ctx, true) === null) return false;
    }
    return true;
  }
  // Body colors (SPEC.md, Thread page): a message that sets a background or
  // a text color anywhere was designed against its own palette, so it keeps
  // a light sheet; one that sets neither renders in the app's colors. Read
  // off the filtered declarations, so a background whose url() the filter
  // dropped doesn't count. A shorthand leaves its unset longhands at
  // 'initial', and CSS-wide keywords set nothing, so neither counts.
  var COLOR_PROPS = ['color', 'background-color', 'background-image'];
  var NO_COLOR = /^(?:initial|inherit|unset|revert|revert-layer|none|transparent|currentcolor|rgba\(0, 0, 0, 0\))$/i;
  function declaresColor(style) {
    return COLOR_PROPS.some(function (p) {
      var v = style.getPropertyValue(p).trim();
      return v !== '' && !NO_COLOR.test(v);
    });
  }
  // A shorthand holding var() leaves every longhand pending substitution:
  // listed, but reading '' (39). Its value is nowhere this filter can read —
  // cssText drops it too once a longhand overrides part of the shorthand —
  // so every one goes. var() inside a shorthand never survives; mail rarely
  // has it.
  function filterDeclarations(style, ctx) {
    var changed = false;
    for (var i = style.length - 1; i >= 0; i--) {
      var p = style.item(i), v = style.getPropertyValue(p);
      if (v === '' || (p.slice(0, 2) === '--' ? CSS_MAY_FETCH.test(v) : !cssValueOK(v, ctx))) {
        style.removeProperty(p);
        changed = true;
      }
    }
    return changed;
  }
  // Sans text renders in MAIL_SANS. The frame's font-src is data: only, so a
  // sender's web font never loads and nearly every stack ends at Arial,
  // Helvetica or sans-serif, which fontconfig answers with Liberation Sans:
  // hinted for Windows, soft at a fractional device scale. MAIL_SANS goes in
  // ahead of the first family in SANS_STAND_INS, so a font the sender named
  // earlier in the list still wins, and nothing is lost when it isn't
  // installed. Serif and monospace stacks are left as sent.
  var MAIL_SANS = 'Inter';
  var SANS_STAND_INS = ['sans-serif', 'system-ui', 'ui-sans-serif', '-apple-system',
    'blinkmacsystemfont', 'arial', 'helvetica', 'helvetica neue', 'helveticaneue',
    'liberation sans', 'verdana', 'tahoma', 'segoe ui', 'roboto', 'calibri',
    'trebuchet ms', 'open sans', 'lato'];
  function substituteSans(families) {
    var list = families.match(/"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^,]+/g) || [];
    for (var i = 0; i < list.length; i++) {
      var name = list[i].trim().replace(/^["']|["']$/g, '').toLowerCase();
      if (name === MAIL_SANS.toLowerCase()) return families;
      if (SANS_STAND_INS.indexOf(name) >= 0) {
        list.splice(i, 0, MAIL_SANS);
        return list.map(function (f) { return f.trim(); }).join(', ');
      }
    }
    return families;
  }
  function substituteFonts(style) {
    var v = style.getPropertyValue('font-family');
    if (v === '') return false;
    var next = substituteSans(v);
    if (next === v) return false;
    style.setProperty('font-family', next, style.getPropertyPriority('font-family'));
    return true;
  }

  // Rules the walk below can see all of: their values live in .style or
  // their children in .cssRules. Anything else goes whole, because it can
  // hold a value outside both — @property's initial-value, @function's
  // parameter defaults (39) — and so can whatever at-rule ships next.
  // @import and @namespace never get here (replaceSync drops @import).
  var RULE_TYPES = ['CSSStyleRule', 'CSSMediaRule', 'CSSSupportsRule',
    'CSSContainerRule', 'CSSLayerBlockRule', 'CSSLayerStatementRule',
    'CSSKeyframesRule', 'CSSKeyframeRule', 'CSSFontFaceRule', 'CSSPageRule',
    'CSSScopeRule', 'CSSStartingStyleRule', 'CSSNestedDeclarations']
    .map(function (n) { return window[n]; })
    .filter(function (c) { return typeof c === 'function'; });
  function knownRule(r) {
    return RULE_TYPES.some(function (c) { return r instanceof c; });
  }
  function filterRules(owner, ctx) {
    var changed = false, rules = owner.cssRules;
    for (var i = rules.length - 1; i >= 0; i--) {
      var r = rules[i];
      if (!knownRule(r)) {
        owner.deleteRule(i);
        changed = true;
        continue;
      }
      if (r.style && filterDeclarations(r.style, ctx)) changed = true;
      if (r.style && declaresColor(r.style)) ctx.colors = true;
      // An @font-face's font-family names the face it defines, not a stack.
      if (r.style && !(r instanceof CSSFontFaceRule) && substituteFonts(r.style)) changed = true;
      if (r.cssRules && filterRules(r, ctx)) changed = true;
    }
    return changed;
  }
  // The CSS text to keep: the original when nothing was removed. A rebuilt
  // sheet carries decoded escapes, so '<' is re-escaped: the text must never
  // close its <style> element when the srcdoc is parsed.
  function filterSheetText(css, ctx, rebuild) {
    var sheet = new CSSStyleSheet();
    try { sheet.replaceSync(css); } catch (e) { return ''; }
    if (!filterRules(sheet, ctx) && !rebuild) return css;
    return sheetText(sheet);
  }
  function sheetText(sheet) {
    return Array.prototype.map.call(sheet.cssRules, function (r) { return r.cssText; })
      .join('\n').replace(/</g, '\\3c ');
  }

  // Invisible remote images (38): an <img> no reader sees is a beacon.
  // Tiny is every declared dimension 3px or less (inline style over the
  // attribute), with at least one declared: a 600x1 divider stays, a lone
  // width=1 goes. Hidden is display:none, visibility:hidden, opacity:0 or a
  // zero width/height/max-width/max-height on the image or any ancestor's
  // inline style. Only inline styles are read: rules in <style> blocks
  // (a class that hides the pixel) would need the cascade, which an inert
  // document doesn't compute, so those pixels load.
  var TINY = 3;
  function zero(v) {
    return v !== '' && parseFloat(v) === 0;
  }
  function hiddenBy(decl) {
    return decl.getPropertyValue('display') === 'none' ||
      decl.getPropertyValue('visibility') === 'hidden' ||
      zero(decl.getPropertyValue('opacity')) ||
      ['width', 'height', 'max-width', 'max-height'].some(function (p) {
        return zero(decl.getPropertyValue(p));
      });
  }
  function invisible(img, root) {
    var decl = htmlStyle.call(img);
    var dims = ['width', 'height'].map(function (p) {
      var css = cssLength(decl.getPropertyValue(p));
      return css !== null ? css : attrLength(getAttr.call(img, p));
    }).filter(function (d) { return d !== null; });
    if (dims.length && dims.every(function (d) { return d <= TINY; })) return true;
    for (var el = img; el; el = el === root ? null : parentEl.call(el)) {
      if (el instanceof HTMLElement && hiddenBy(htmlStyle.call(el))) return true;
    }
    return false;
  }

  // Every other attribute (40): SVG presentation attributes (mask, fill,
  // filter, clip-path, marker-*, cursor…) are CSS values that fetch, and
  // element.style never shows them. One that could fetch goes, unless its
  // only references are same-document url(#id).
  var URL_ATTRS = { src: 1, poster: 1, background: 1, href: 1, 'xlink:href': 1, srcset: 1, style: 1 };
  var FRAGMENT_REF = /url\(\s*(['"]?)#[^'"()\\\s]*\1\s*\)/gi;
  function attrValueOK(v) {
    if (/\\/.test(v)) return !CSS_MAY_FETCH.test(v);
    v = v.replace(FRAGMENT_REF, '');
    return !/url\s*\(/i.test(v) && !CSS_FETCHES.test(v);
  }

  var LINK_OK = /^(?:https?:\/\/|mailto:)/i;

  // captureLd is the uponSanitizeElement hook assemble() holds for the one
  // sanitize call: it copies the text of an HTML <script> whose type,
  // trimmed and lowercased, is exactly application/ld+json, and nothing
  // else, into out; the element itself goes as DOMPurify always removes it,
  // and the text is only ever handed to JSON.parse (actions.js). Only a
  // script in the document tree counts: every ancestor an HTML element up
  // to <html>, none of them <noscript> (whose parse depends on scripting,
  // 21) or <template> (whose content isn't in the tree). DOMPurify drops
  // both whole without visiting their content anyway. Comments and raw
  // text never make an element. At most LD_BLOCKS + 1 are kept, the extra
  // one saying there were too many; a text past LD_BYTES UTF-16 units (so
  // past that many bytes) is kept as false.
  var HTML_NS = 'http://www.w3.org/1999/xhtml';
  var LD_BLOCKS = 4, LD_BYTES = 65536;
  var textOf = getter(Node.prototype, 'textContent');
  var nsOf = getter(Element.prototype, 'namespaceURI');
  var localOf = getter(Element.prototype, 'localName');
  var ownerOf = getter(Node.prototype, 'ownerDocument');
  function captureLd(node, out) {
    if (out.length > LD_BLOCKS || node.nodeType !== 1) return;
    if (localOf.call(node) !== 'script' || nsOf.call(node) !== HTML_NS) return;
    var type = getAttr.call(node, 'type');
    if (type === null || htmlTrim(type).toLowerCase() !== 'application/ld+json') return;
    var last = null;
    for (var p = parentEl.call(node); p; p = parentEl.call(p)) {
      var name = localOf.call(p);
      if (nsOf.call(p) !== HTML_NS || name === 'noscript' || name === 'template') return;
      last = p;
    }
    if (!last || last !== docElement.call(ownerOf.call(node))) return;
    var text = textOf.call(node);
    out.push(text.length > LD_BYTES ? false : text);
  }

  function postProcess(root, ctx) {
    // Receipt pixels by shape, before anything counts them as remote. Every
    // URL the image could load is a candidate: its src, its srcset, and the
    // srcset of each <source> of its <picture>, classified exactly as
    // below. One that is remote, or refused for its host, makes an
    // invisible image a beacon; data:, cid: and part URLs never do. Each
    // distinct URL removed is recorded once: by host where refused for it,
    // else by shape. A picture's sources go only once no image of it is
    // left (the browser would load a surviving source's candidate into a
    // removed image's place; a visible image beside it still uses them),
    // and only then are their URLs recorded as removed; so a removed
    // image's own URL that a source of its picture names is not recorded
    // with it, since that source may still load it. A picture's sources
    // are classified once, at its first image, whatever its count of
    // images.
    var pictures = new Map(), emptied = [];
    var remoteOf = function (raws) {
      var out = [], fetches = false;
      raws.forEach(function (raw) {
        var c = classifyImage(raw, ctx);
        if (c.receipt) {
          dropped(ctx, c.receipt.hostname, 'host', c.receipt.href);
          fetches = true;
        } else if (c.v !== null && isRemote(c.v, ctx)) {
          out.push(new URL(c.v, ctx.base));
          fetches = true;
        }
      });
      return { urls: out, fetches: fetches };
    };
    var srcsetURLs = function (srcset, into) {
      if (srcset) parseSrcset(srcset).forEach(function (c) { into.push(c.url); });
      return into;
    };
    var pictureOf = function (pic) {
      var rec = pictures.get(pic);
      if (rec) return rec;
      var sources = all(pic, ':scope > source'), raws = [];
      sources.forEach(function (s) { srcsetURLs(getAttr.call(s, 'srcset'), raws); });
      var theirs = remoteOf(raws), named = Object.create(null);
      theirs.urls.forEach(function (u) { named[u.href] = true; });
      rec = { sources: sources, urls: theirs.urls, fetches: theirs.fetches, named: named, emptied: false };
      pictures.set(pic, rec);
      return rec;
    };
    all(root, 'img').forEach(function (el) {
      var pic = parentEl.call(el);
      var own = srcsetURLs(getAttr.call(el, 'srcset'), []);
      var src = getAttr.call(el, 'src');
      if (src !== null) own.push(src);
      var mine = remoteOf(own);
      var rec = pic && localOf.call(pic) === 'picture' ? pictureOf(pic) : null;
      if ((mine.fetches || (rec && rec.fetches)) && invisible(el, root)) {
        mine.urls.forEach(function (u) {
          if (!rec || !rec.named[u.href]) dropped(ctx, u.hostname, 'shape', u.href);
        });
        removeEl.call(el);
        if (rec && rec.sources.length && !rec.emptied) {
          rec.emptied = true;
          emptied.push(pic);
        }
      }
    });
    emptied.forEach(function (pic) {
      if (all(pic, ':scope > img').length) return;
      var rec = pictures.get(pic);
      rec.urls.forEach(function (u) { dropped(ctx, u.hostname, 'shape', u.href); });
      rec.sources.forEach(function (s) { removeEl.call(s); });
    });

    // Images and everything else that fetches as an image under img-src.
    var urlAttrs = ['src', 'poster', 'background', 'href', 'xlink:href'];
    allSelf(root, '[src], [poster], [background], [href], [*|href]').forEach(function (el) {
      urlAttrs.forEach(function (name) {
        if ((name === 'href' || name === 'xlink:href') && /^(a|area)$/i.test(el.localName)) return;
        var raw = getAttr.call(el, name);
        if (raw === null) return;
        var v = imageURL(raw, ctx, imageAttr(el, name));
        if (v === null) removeAttr.call(el, name);
        else if (v !== raw) setAttr.call(el, name, v);
      });
    });

    allSelf(root, '*').forEach(function (el) {
      Array.prototype.slice.call(attrsOf.call(el)).forEach(function (a) {
        if (!hasOwn.call(URL_ATTRS, a.name.toLowerCase()) && !attrValueOK(a.value)) removeAttr.call(el, a.name);
      });
    });

    // srcset: what classifies stays, remote candidates included; the last
    // pass keeps a remote one only where it maps (24: a data: src does not
    // stop the browser from choosing a remote 2x candidate, which CSP then
    // blocks, leaving a broken image).
    var withImage = new Map();
    all(root, '[srcset]').forEach(function (el) {
      var kept = [], asImage = (localOf.call(el) === 'img' && nsOf.call(el) === HTML_NS) || pictureSource(el, withImage);
      parseSrcset(getAttr.call(el, 'srcset')).forEach(function (c) {
        var v = imageURL(c.url, ctx, asImage);
        if (v === null) return;
        kept.push(c.desc ? v + ' ' + c.desc : v);
      });
      if (kept.length) setAttr.call(el, 'srcset', kept.join(', '));
      else removeAttr.call(el, 'srcset');
    });

    // CSS: cid rewrite and the URL filter.
    allSelf(root, '[style]').forEach(function (el) {
      var css = getAttr.call(el, 'style');
      var next = rewriteCssCids(css, ctx);
      if (next !== css) setAttr.call(el, 'style', next);
      var decl = el.style;
      if (!decl || typeof decl.removeProperty !== 'function') {
        // No CSSOM for this element: keep nothing that could fetch.
        if (/url|image|src\(|\\/i.test(next)) removeAttr.call(el, 'style');
        return;
      }
      filterDeclarations(decl, ctx);
      if (declaresColor(decl)) ctx.colors = true;
      substituteFonts(decl);
    });
    all(root, 'font[face]').forEach(function (el) {
      var face = getAttr.call(el, 'face'), next = substituteSans(face);
      if (next !== face) setAttr.call(el, 'face', next);
    });
    all(root, 'style').forEach(function (el) {
      var css = el.textContent;
      // An SVG <style> can hold elements, and its sheet is built from its own
      // text nodes only, while textContent joins theirs in: a comment opened
      // in one child hides a rule from this filter, not from the browser
      // (40). Flatten, so the text checked is the text applied, and rebuild
      // it, which drops the comments the split was hiding behind.
      var split = !!firstChildEl.call(el);
      if (split) el.textContent = css;
      var next = filterSheetText(rewriteCssCids(css, ctx), ctx, split);
      if (next !== css) el.textContent = next;
    });

    // Links: only explicit http(s)/mailto survive, all open in a new tab
    // without opener or referrer (17). Relative and fragment hrefs are
    // dropped: they resolve against the app page (07, 30), and a fragment
    // can't scroll a frame that is sized to its content anyway. So is any
    // link to the app's own origin, however spelled (appLink, 71): its
    // text stays. One that passes is cleaned (cleanLink, docs/trackers.md
    // step 3) under the same test, so what the frame holds, what the hints
    // and the guess read and what opens are the one cleaned string.
    var linkOK = function (u) { return LINK_OK.test(u.trim()) && !appLink(u, ctx.origin); };
    all(root, 'a, area').forEach(function (el) {
      ['href', 'xlink:href'].forEach(function (name) {
        var raw = getAttr.call(el, name);
        if (raw === null) return;
        if (!linkOK(raw)) {
          removeAttr.call(el, name);
          return;
        }
        var clean = cleanLink(raw, TRACKERS, linkOK).url;
        if (clean !== raw) setAttr.call(el, name, clean);
      });
      setAttr.call(el, 'target', '_blank');
      setAttr.call(el, 'rel', 'noopener noreferrer');
      removeAttr.call(el, 'ping');
      removeAttr.call(el, 'attributionsrc');
    });

    // Legacy color attributes, as they survived the filters above:
    // bgcolor/text on body, table and td, color on font, and a background
    // image, which assumes its own text color just as much.
    allSelf(root, '[bgcolor], [text], [color], [background]').forEach(function (el) {
      ['bgcolor', 'text', 'color', 'background'].forEach(function (name) {
        var v = getAttr.call(el, name);
        if (v !== null && v.trim() !== '') ctx.colors = true;
      });
    });

    mapImages(root, ctx);
  }

  // mapImages is the last pass (docs/trackers.md, 4c: classify, drop, then
  // map). Every drop has happened; what is left of the message's remote
  // URLs is looked up in the map, where it would load as an image, and
  // rewritten to its /img path, or listed in ctx.unmapped for the page to
  // ask for. Nothing it writes goes back through classification or joins
  // ctx.parts: an /img path the message wrote itself was dropped above as
  // the same-origin URL it is. Where it would load as an image: an
  // attribute imageAttr names; a srcset of an <img> or of a <source> its
  // picture's image is chosen from (pictureSource), whose remote
  // candidates stay only when mapped, and of which only an <img>'s first
  // remote candidate is listed, and only when its own src isn't a remote
  // URL (the lazy-load shape, a data: placeholder beside the real srcset);
  // and url() in CSS that survived the filter, read through the browser's
  // own parser (so a comment is no URL), but in @font-face, which loads a
  // font. A <div src> asks for nothing. One walk, in document order.
  function mapImages(root, ctx) {
    var withImage = new Map();
    var urlAttrs = ['src', 'poster', 'background', 'href', 'xlink:href'];
    allSelf(root, '*').forEach(function (el) {
      var src = getAttr.call(el, 'src');
      var srcRemote = src !== null && isRemote(src.trim(), ctx);
      urlAttrs.forEach(function (name) {
        if (!imageAttr(el, name)) return;
        var raw = getAttr.call(el, name);
        if (raw === null) return;
        var path = mapURL(raw.trim(), ctx, true);
        if (path) setAttr.call(el, name, path);
      });
      var srcset = getAttr.call(el, 'srcset');
      if (srcset !== null) {
        var img = localOf.call(el) === 'img' && nsOf.call(el) === HTML_NS;
        var asImage = img || pictureSource(el, withImage);
        var kept = [], first = true;
        parseSrcset(srcset).forEach(function (c) {
          if (!isRemote(c.url, ctx)) {
            kept.push(c.desc ? c.url + ' ' + c.desc : c.url);
            return;
          }
          var path = asImage ? mapURL(c.url, ctx, img && first && !srcRemote) : null;
          first = false;
          if (path) kept.push(c.desc ? path + ' ' + c.desc : path);
        });
        var next = kept.join(', ');
        if (!kept.length) removeAttr.call(el, 'srcset');
        else if (next !== srcset) setAttr.call(el, 'srcset', next);
      }
      if (getAttr.call(el, 'style') !== null && el.style && typeof el.style.setProperty === 'function') mapDeclarations(el.style, ctx);
      if (localOf.call(el) === 'style') {
        var sheet = new CSSStyleSheet();
        try { sheet.replaceSync(textOf.call(el)); } catch (e) { return; }
        if (mapRules(sheet, ctx)) el.textContent = sheetText(sheet);
      }
    });
  }
  // mapURL: the URL's /img path when the map holds it, else null, listing
  // it (once, at most UNMAPPED_MAX) if list and it is a URL the fetcher
  // could take. A URL that isn't remote is neither.
  var UNMAPPED_MAX = 100;
  function mapURL(url, ctx, list) {
    if (!isRemote(url, ctx)) return null;
    var path = mappedPath(ctx.images, ctx.imgBase, url);
    if (path) return path;
    if (list && !ctx.partsOnly && askable(url) && !ctx.unmappedSeen[url] && ctx.unmapped.length < ctx.unmappedMax) {
      ctx.unmappedSeen[url] = true;
      ctx.unmapped.push(url);
    }
    return null;
  }
  // mapDeclarations rewrites each mapped URL in style's values that fetch,
  // and lists the rest: only a string that loads as an image
  // (cssImageStrings), never one that is text, as content's is. The filter
  // left only values whose every string is a URL it accepted
  // (cssValueOK), serialised quoted; an opaque one (var() and the like)
  // that survived fetches nothing.
  function mapDeclarations(style, ctx) {
    var changes = [];
    for (var i = 0; i < style.length; i++) {
      var p = style.item(i), v = style.getPropertyValue(p);
      if (p.slice(0, 2) === '--' || !CSS_FETCHES.test(v) || CSS_OPAQUE.test(v)) continue;
      var out = '', last = 0, changed = false;
      cssImageStrings(v).forEach(function (t) {
        var path = mapURL(cssUnescape(t[2]), ctx, true);
        if (!path) return;
        out += v.slice(last, t[0]) + '"' + path + '"';
        last = t[1];
        changed = true;
      });
      if (changed) changes.push([p, out + v.slice(last), style.getPropertyPriority(p)]);
    }
    changes.forEach(function (c) { style.setProperty(c[0], c[1], c[2]); });
    return changes.length > 0;
  }
  function mapRules(owner, ctx) {
    var changed = false, rules = owner.cssRules;
    for (var i = 0; i < rules.length; i++) {
      var r = rules[i];
      if (r instanceof CSSFontFaceRule) continue;
      if (r.style && mapDeclarations(r.style, ctx)) changed = true;
      if (r.cssRules && mapRules(r, ctx)) changed = true;
    }
    return changed;
  }

  // ---- quote fold -----------------------------------------------------------
  // Gmail's trimmed content: a reply's copy of what it answers, at the end
  // of the body, folds behind "···". Only by the markers clients write
  // around it, and only when it is trailing (nothing after it but blank
  // space), something comes before it, and it isn't a forward.
  var nextSib = getter(Node.prototype, 'nextSibling');
  var prevSib = getter(Node.prototype, 'previousSibling');
  var parentOf = getter(Node.prototype, 'parentNode');
  var nodeTypeOf = getter(Node.prototype, 'nodeType');
  var localNameOf = getter(Element.prototype, 'localName');
  var lastChildOf = getter(Node.prototype, 'lastChild');
  function nameOf(n) { return nodeTypeOf.call(n) === 1 ? localNameOf.call(n) : ''; }
  var closestEl = Element.prototype.closest;
  // Gmail (ours too), Apple Mail and Thunderbird, Yahoo, Proton; Outlook's
  // copy is the rest of its container from #appendonsend, the <hr> or
  // #divRplyFwdMsg (the From:/Sent: block).
  var QUOTE_SEL = '.gmail_quote, blockquote[type="cite" i], .yahoo_quoted, .protonmail_quote, #appendonsend, #divRplyFwdMsg';
  var OUTLOOK_SEL = '#appendonsend, #divRplyFwdMsg';
  var FORWARD = /forwarded message|begin forwarded|weitergeleitete nachricht|message transf[ée]r[ée]|mensaje reenviado|(?:subject|betreff|objet|asunto)\s*:\s*(?:fwd?|wg|tr|rv)\s*:/i;
  var NO_TEXT = { style: 1, script: 1, title: 1, template: 1 };
  var NO_FOLD_IN = { table: 1, tbody: 1, thead: 1, tfoot: 1, tr: 1, ul: 1, ol: 1, dl: 1 };

  // textIn is node's rendered-ish text (no style sheets), up to limit
  // chars. A walker, not recursion: nesting is the sender's to choose (31).
  var ownerOf = getter(Node.prototype, 'ownerDocument');
  var createWalker = Document.prototype.createTreeWalker;
  var TEXT_FILTER = {
    acceptNode: function (n) {
      if (nodeTypeOf.call(n) !== 1) return NodeFilter.FILTER_ACCEPT;
      return NO_TEXT[localNameOf.call(n)] ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_SKIP;
    },
  };
  function textIn(node, limit) {
    var t = nodeTypeOf.call(node);
    if (t === 3) return node.data.slice(0, limit);
    if (t !== 1 || NO_TEXT[localNameOf.call(node)]) return '';
    var w = createWalker.call(ownerOf.call(node), node, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT, TEXT_FILTER);
    var out = '';
    for (var n = w.nextNode(); n && out.length < limit; n = w.nextNode()) out += n.data;
    return out.slice(0, limit);
  }
  function blank(node) {
    if (nameOf(node) === 'img' || (nodeTypeOf.call(node) === 1 && all(node, 'img').length)) return false;
    return !/\S/.test(textIn(node, 4096));
  }
  // anyAfter: something shows after node, up to body.
  function anyAfter(node, body) {
    for (var n = node; n && n !== body; n = parentOf.call(n)) {
      for (var s = nextSib.call(n); s; s = nextSib.call(s)) if (!blank(s)) return true;
    }
    return false;
  }
  function anyBefore(node, body) {
    for (var n = node; n && n !== body; n = parentOf.call(n)) {
      for (var s = prevSib.call(n); s; s = prevSib.call(s)) if (!blank(s)) return true;
    }
    return false;
  }
  // quoteRange is the run of siblings [first, last] candidate c folds as.
  function quoteRange(c) {
    var parent = parentOf.call(c);
    if (matches.call(c, OUTLOOK_SEL)) {
      var first = c, p = prevSib.call(c);
      while (p && nodeTypeOf.call(p) === 3 && blank(p)) p = prevSib.call(p);
      if (p && nameOf(p) === 'hr') first = p;
      return { first: first, last: lastChildOf.call(parent) };
    }
    // The attribution ("On …, Ann wrote:") just above it goes with it.
    var a = prevSib.call(c);
    while (a && (nodeTypeOf.call(a) !== 1 || nameOf(a) === 'br') && blank(a)) a = prevSib.call(a);
    if (a && (nodeTypeOf.call(a) === 3 || nodeTypeOf.call(a) === 1)) {
      var t = textIn(a, 401).trim();
      if ((nodeTypeOf.call(a) === 1 && matches.call(a, '.moz-cite-prefix')) || (t.length <= 400 && attribution(t))) return { first: a, last: c };
    }
    return { first: c, last: c };
  }
  function rangeText(r, limit) {
    var out = '';
    for (var n = r.first; n && out.length < limit; n = nextSib.call(n)) {
      out += textIn(n, limit - out.length) + '\n';
      if (n === r.last) break;
    }
    return out;
  }

  // foldQuote wraps the body's trailing quote in a closed (or, with open,
  // open) details.pneu-qfold; true if it found one.
  function foldQuote(root, doc, open) {
    var body = all(root, 'body')[0];
    if (!body) return false;
    var cands = all(body, QUOTE_SEL).filter(function (c) {
      var up = parentOf.call(c);
      return !(up && nodeTypeOf.call(up) === 1 && closestEl.call(up, QUOTE_SEL));
    });
    for (var i = 0; i < cands.length; i++) {
      var r = quoteRange(cands[i]), parent = parentOf.call(r.first);
      // The blank lines between the reply and the quote go in with it, so
      // the pill sits right under the reply.
      for (var b = prevSib.call(r.first); b && (nodeTypeOf.call(b) !== 1 || nameOf(b) === 'br') && blank(b); b = prevSib.call(b)) r.first = b;
      if (!parent || NO_FOLD_IN[nameOf(parent)]) continue;
      if (anyAfter(r.last, body) || !anyBefore(r.first, body)) continue;
      // A forward's marker can sit just above the copy, too.
      var above = prevSib.call(r.first);
      if (FORWARD.test(rangeText(r, 600)) || (above && FORWARD.test(textIn(above, 300)))) return false;
      var details = doc.createElement('details');
      setAttr.call(details, 'class', 'pneu-qfold');
      if (open) setAttr.call(details, 'open', '');
      var summary = doc.createElement('summary');
      setAttr.call(summary, 'title', 'Show quoted text');
      summary.textContent = '···';
      details.appendChild(summary);
      parent.insertBefore(details, r.first);
      for (var n = r.first, stop = false; n && !stop; ) {
        var next = nextSib.call(n);
        stop = n === r.last;
        details.appendChild(n);
        n = next;
      }
      return true;
    }
    return false;
  }

  // The frame's html{} rule, one of two. Sheet: the mail's own palette on
  // an off-white page, the way it was designed. Themed: the app's colors,
  // which come from our stylesheet (app.js reads --bg/--fg/--accent and
  // color-scheme), never from mail; they are still held to a strict shape
  // before reaching CSS text, and anything else falls back to the sheet.
  var SHEET_RULE = 'html{background:#f2f2ef;color:#000;color-scheme:light;overflow-y:hidden}';
  var HEX = /^#[0-9a-fA-F]{6}$/;
  var SCHEME = /^(light|dark)$/;
  function themedRule(t) {
    if (!t || !HEX.test(t.bg) || !HEX.test(t.fg) || !HEX.test(t.accent) || !SCHEME.test(t.scheme)) return null;
    return 'html{background:' + t.bg + ';color:' + t.fg + ';color-scheme:' + t.scheme + ';overflow-y:hidden}' +
      'a{color:' + t.accent + '}';
  }
  var FRAME_STYLE =
    'body{margin:8px;font:14px/1.45 ' + MAIL_SANS + ',sans-serif;overflow-wrap:break-word}' +
    'img{max-width:100%;height:auto}' +
    'pre{white-space:pre-wrap}' +
    'details.pneu-qfold>summary{display:inline-block;list-style:none;cursor:pointer;margin:4px 0;padding:0 .8ch;' +
    'line-height:1.3;border-radius:2px;background:color-mix(in srgb,currentColor 12%,transparent);opacity:.75;user-select:none}' +
    'details.pneu-qfold>summary::-webkit-details-marker{display:none}' +
    'details.pneu-qfold>summary:hover{opacity:1}';

  var TRACKERS_MAX = 64;

  // Builds the srcdoc string. Exposed for tests; callers want renderMailFrame.
  function assemble(html, cids, origin, opts) {
    opts = opts || {};
    cids = cids || {};
    var base = opts.base || document.baseURI;
    var parts = Object.create(null);
    Object.keys(cids).forEach(function (k) {
      try { parts[new URL(cids[k], base).href] = true; } catch (e) { /* skip */ }
    });
    if (!TRACKERS) throw TRACKERS_ERROR;
    var ctx = {
      cids: cids, origin: origin, base: base, parts: parts,
      partBase: partBaseFor(opts.partBase, origin),
      imgBase: imgBaseFor(opts.imgBase, origin, !!opts.partsOnly),
      images: opts.images !== null && typeof opts.images === 'object' ? opts.images : null,
      partsOnly: !!opts.partsOnly,
      unmapped: [], unmappedSeen: Object.create(null), // mapImages: what the page may ask for
      // trackeval counts every one (listAll); the page asks for 100 at most.
      unmappedMax: opts.listAll === true ? Infinity : UNMAPPED_MAX,
      colors: false, // set by postProcess: the mail declares its own colors
      trackers: [], // receipt pixels postProcess removed (dropped)
      drops: [], dropURLs: Object.create(null), // the same, once per URL
    };

    // JSON-LD (docs/actions.md, Primary link): read out of the very document
    // DOMPurify parses, as it walks it, before the script goes. Hooks are
    // global, so this one lives only for this call.
    var ld = [];
    var capture = function (node) { captureLd(node, ld); };
    DOMPurify.addHook('uponSanitizeElement', capture);
    var root;
    try {
      root = DOMPurify.sanitize(String(html), PURIFY_CONFIG);
    } finally {
      DOMPurify.removeHook('uponSanitizeElement', capture);
    }
    var doc = root.ownerDocument;
    var A = Pneu.actions;
    var action = A && A.declaredAction ? A.declaredAction(ld, [origin, location.origin]) : null;
    postProcess(root, ctx);
    var folded = opts.fold ? foldQuote(root, doc, !!opts.quotesOpen) : false;
    var themed = ctx.colors ? null : themedRule(opts.theme);

    var head = all(root, 'head')[0];
    if (!head) {
      head = doc.createElement('head');
      root.insertBefore(head, root.firstChild);
    }
    var csp = cspFor(origin, ctx.imgBase, ctx.partBase, ctx.partsOnly);
    function meta(attr, name, content) {
      var m = doc.createElement('meta');
      setAttr.call(m, attr, name);
      setAttr.call(m, 'content', content);
      return m;
    }
    var style = doc.createElement('style');
    style.textContent = (themed || SHEET_RULE) + FRAME_STYLE;
    var baseEl = doc.createElement('base');
    setAttr.call(baseEl, 'target', '_blank');
    // Inserted in reverse so the CSP meta ends up the first child of <head>,
    // before anything that could fetch. Our style comes before the mail's so
    // the mail's own rules win.
    [style, baseEl,
     meta('http-equiv', 'x-dns-prefetch-control', 'off'),
     meta('name', 'referrer', 'no-referrer'),
     meta('http-equiv', 'Content-Security-Policy', csp)].forEach(function (el) {
      head.insertBefore(el, head.firstChild);
    });

    var trackers = [], seen = Object.create(null), more = 0;
    ctx.trackers.forEach(function (t) {
      var k = t.why + ' ' + t.host;
      if (seen[k]) return;
      seen[k] = true;
      if (trackers.length < TRACKERS_MAX) trackers.push(t);
      else more++;
    });
    var b = blockedList(ctx.drops);

    return {
      srcdoc: '<!DOCTYPE html>' + root.outerHTML, csp: csp, unmapped: ctx.unmapped,
      colors: ctx.colors, sheet: !themed, action: action, ldBlocks: ld.length, folded: folded,
      trackers: trackers, trackersMore: more,
      blocked: b.blocked, blockedMore: b.more, blockedNamed: b.named, blockedImages: ctx.drops.length,
    };
  }

  function sizeFrame(frame) {
    var doc = frame.contentDocument;
    if (!doc) return;
    var html = docElement.call(doc);
    if (!html) return;
    // scrollHeight is the content extent (absolutely positioned overflow
    // included, 27) but never less than the viewport. If it exceeds the
    // viewport the content grew and it is exact. Otherwise the content may
    // have shrunk: measure against a zero-height viewport. That also means
    // vh/100%-height layouts and inset:0 overlays (27) measure as nothing
    // instead of feeding back into the frame height. The parent's min-height
    // holds the app's layout still while the frame is momentarily 0 tall.
    // The sheet's border sits inside a border-box height; margins sit
    // outside it and need nothing.
    var cs = getComputedStyle(frame), edge = 0;
    if (cs.boxSizing === 'border-box') {
      edge = ['borderTopWidth', 'borderBottomWidth', 'paddingTop', 'paddingBottom']
        .reduce(function (n, p) { return n + (parseFloat(cs[p]) || 0); }, 0);
    }
    var viewport = frame.clientHeight;
    var h = scrollHeight.call(html);
    if (h <= viewport) {
      var holder = frame.parentNode, held = holder && holder.style.minHeight;
      if (holder) holder.style.minHeight = holder.getBoundingClientRect().height + 'px';
      frame.style.height = edge + 'px';
      h = scrollHeight.call(html);
      if (holder) holder.style.minHeight = held;
    }
    h = Math.min(Math.max(h, 1), MAX_HEIGHT) + edge;
    frame.style.height = h + 'px';
    // A mail too wide for the column scrolls sideways inside the frame (28);
    // give the scrollbar its own room so it doesn't cover the last line.
    var bar = frame.clientHeight - clientHeight.call(html);
    if (bar > 0) frame.style.height = Math.min(h + bar, MAX_HEIGHT) + 'px';
  }

  // attach sizes the frame and hands its keys to the app once per document:
  // as soon as it is parsed (watchParse), or at load, whichever comes first.
  // load waits for every subresource, so a mail with a slow remote image
  // would otherwise stay 0 tall until that host answered; the observer
  // follows the images in as they arrive.
  function attach(frame) {
    var ro = null;
    frame.__pneuSetup = function (doc) {
      if (!doc || frame.__pneuDoc === doc) return;
      frame.__pneuDoc = doc;
      if (ro) ro.disconnect();
      ro = new ResizeObserver(function () { sizeFrame(frame); });
      var body = docBody.call(doc);
      if (body) ro.observe(body);
      ro.observe(docElement.call(doc));
      sizeFrame(frame);
      // Keystrokes land in the frame once it has focus; hand them to the app.
      // The listener lives in the parent's realm, so the sandbox's disabled
      // scripting doesn't apply to it.
      if (frame.__pneuKeys) doc.addEventListener('keydown', frame.__pneuKeys);
      if (frame.__pneuKeyup) doc.addEventListener('keyup', frame.__pneuKeyup);
    };
    frame.addEventListener('load', function () { frame.__pneuSetup(frame.contentDocument); });
  }

  // watchParse sets the frame up once the srcdoc document replacing old has
  // been parsed, checking each frame until then (or until load does it).
  // The frame may not be in the page yet: its document comes once it is;
  // one left out (or taken out) for a second is given up on.
  function watchParse(frame, old) {
    var seq = frame.__pneuParse = (frame.__pneuParse || 0) + 1, away = 0;
    (function check() {
      if (frame.__pneuParse !== seq) return; // re-rendered meanwhile
      if (!frame.isConnected && ++away > 60) return;
      var doc = frame.contentDocument;
      if (doc && doc === frame.__pneuDoc && doc !== old) return; // load got there
      if (doc && doc !== old && doc.URL === 'about:srcdoc' && doc.readyState !== 'loading') {
        frame.__pneuSetup(doc);
        return;
      }
      requestAnimationFrame(check);
    })();
  }

  // renderMailFrame(html, cids, origin, opts) → { frame, unmapped, colors, sheet, action, folded,
  //   trackers, trackersMore, blocked, blockedMore, blockedNamed, blockedImages }
  //   html    raw message HTML (untrusted)
  //   cids    { "<content-id without brackets>": "/part/…/n" }
  //   origin  the app origin, for img-src and the same-origin checks
  //   opts.images        the frame's image map from the server, { url:
  //                      '/img/<account>/<gen>/<n>' }: a remote URL it
  //                      holds is rewritten to its path (mapImages)
  //   opts.imgBase       this frame's image prefix, '/img/<account>/<gen>/'
  //                      (imgBaseOf reads it off the map). Names img-src's
  //                      image source; a value of the map is used only if
  //                      it is this followed by a canonical decimal.
  //                      Missing or invalid (imgBaseFor), nothing is mapped
  //                      and no image source is named.
  //   opts.partsOnly     the phone's frame: this message's parts and data:
  //                      only, imgBase ignored and nothing listed (cspFor)
  //   opts.partBase      this message's part prefix, e.g.
  //                      '/part/personal/' + encodeURIComponent(msgid) + '/'
  //                      (matching the server's url.PathEscape). Narrows
  //                      img-src and the same-origin filter; missing or
  //                      invalid (partBaseFor), nothing of the app's: no
  //                      part loads, on the desk too.
  //   opts.frame         re-render into this existing iframe
  //   opts.onKeydown     receives keydown events from inside the frame
  //   opts.onKeyup       receives keyup events from inside the frame
  //   opts.base          base URL relative URLs resolve against (default: document.baseURI)
  //   opts.fold          fold the trailing quote (foldQuote); opts.quotesOpen
  //                      draws that fold open
  //   opts.theme         { bg, fg, accent: '#rrggbb', scheme: 'light'|'dark' }:
  //                      the app's colors, for a mail that declares none.
  //                      Missing or malformed: the light sheet.
  // unmapped is the distinct remote https URLs, at most 2,048 bytes and 100
  // of them, in document order, that would load as an image and the map
  // doesn't hold: what the page may ask the server for (none with
  // partsOnly). colors
  // when it declares its own background or text color; sheet when the frame
  // renders as the light sheet (colors, or no usable theme), which is also
  // the frame's class. action is the message's declared JSON-LD action,
  // {url, name} (actions.js declaredAction; null without actions.js loaded),
  // for the o chip; ldBlocks how many blocks were captured (the harness);
  // folded whether a quote was folded. trackers is the receipt pixels removed
  // (38), [{ host, why: 'host' | 'shape', name }]: host lowercased without
  // trailing dots, one per URL a removed image could have loaded; name the
  // matching trackers.js pixel entry's, else null; deduped
  // by (host, why) in the order found, at most 64, trackersMore the number
  // past that (scripts/trackeval reads these). blocked is the same drops
  // for display (blockedList): named services first, then unnamed hosts,
  // at most 8, blockedMore the entries past that, blockedNamed the named
  // services in all, blockedImages the number of distinct image URLs
  // removed. The thread header's chip
  // (actions.js blockedChip) draws it; names come only from trackers.js.
  // Throws, rendering nothing, if trackers.js was missing or invalid when
  // this file loaded.
  Pneu.renderMailFrame = function (html, cids, origin, opts) {
    opts = opts || {};
    var built = assemble(html, cids, origin, opts);
    var frame = opts.frame;
    if (!frame) {
      frame = document.createElement('iframe');
      frame.className = 'mail';
      frame.title = 'Message body';
      attach(frame);
    }
    if (opts.onKeydown) frame.__pneuKeys = opts.onKeydown;
    if (opts.onKeyup) frame.__pneuKeyup = opts.onKeyup;
    // Attributes before srcdoc: sandbox flags are captured at navigation.
    frame.setAttribute('sandbox', SANDBOX);
    frame.setAttribute('referrerpolicy', 'no-referrer');
    frame.classList.toggle('sheet', built.sheet);
    // The only unsafe sink: a DOM property, never string-built markup (34).
    var old = frame.contentDocument;
    frame.srcdoc = built.srcdoc;
    watchParse(frame, old);
    return {
      frame: frame, unmapped: built.unmapped, colors: built.colors, sheet: built.sheet,
      action: built.action, ldBlocks: built.ldBlocks, folded: built.folded,
      trackers: built.trackers, trackersMore: built.trackersMore,
      blocked: built.blocked, blockedMore: built.blockedMore, blockedNamed: built.blockedNamed,
      blockedImages: built.blockedImages,
    };
  };

  Pneu.assembleMailDocument = assemble;
  // The page's half of the image map (app.js, viewer.js): the base its
  // values name, what to ask for, the control's words, the POST batches.
  Pneu.mailImages = Object.freeze({
    imgBaseOf: imgBaseOf, imagesToAsk: imagesToAsk, imagesLabel: imagesLabel, imageBatches: imageBatches,
    keepFinal: keepFinal,
  });
  Pneu.MAILFRAME_SANDBOX = SANDBOX;
})(this);
