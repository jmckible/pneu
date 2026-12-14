// node --test web/mailframe.test.js — the mail frame's policy (the pure half
// of web/static/mailframe.js). Lives outside web/static so the embed doesn't
// serve it.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const M = require('./static/mailframe.js');

const desk = 'http://pneu.localhost:7317';
const phone = 'https://host.tailnet-example.ts.net:7321';
const narrow = '/part/personal/m%40hostile.test/';

// directives parses a policy into { name: [sources] }.
function directives(csp) {
  const out = {};
  for (const d of csp.split(';')) {
    const [name, ...sources] = d.trim().split(/\s+/);
    if (name) out[name] = sources;
  }
  return out;
}

const gen = 'ab'.repeat(32);
const img = '/img/personal/' + gen + '/';

// One policy on both (docs/trackers.md 4d): this frame's images and this
// message's parts by path, data:, and never a scheme source, whatever the
// frame is given.
test('the frame: its image base, its part base, data:, and never a scheme source', () => {
  for (const origin of [desk, phone]) {
    assert.equal(M.cspFor(origin, img, narrow),
      "default-src 'none'; img-src " + origin + img + ' ' + origin + narrow + " data:; style-src 'unsafe-inline'; font-src data:");
    assert.equal(M.cspFor(origin, '', narrow),
      "default-src 'none'; img-src " + origin + narrow + " data:; style-src 'unsafe-inline'; font-src data:");
    assert.equal(M.cspFor(origin, img, ''),
      "default-src 'none'; img-src " + origin + img + " data:; style-src 'unsafe-inline'; font-src data:");
    assert.equal(M.cspFor(origin, '', ''), "default-src 'none'; img-src data:; style-src 'unsafe-inline'; font-src data:");
  }
});

// No scheme but data:, no host but the frame's own origin and only with
// one of its two prefixes; with no valid prefix, nothing of the app's at
// all. Every combination of valid and invalid bases, on the desk's origin
// and the phone's. The bases go through the validators, as assemble
// passes them.
test('the frame: never a scheme source nor another host, on the desk or the phone', () => {
  const bads = ['/part/a/../../status/', '/part/x y/', "/part/a/'; img-src https:/", undefined, '/part/', '/status/',
    '/img/a/' + gen + '/../../status/', "/img/a/' https:/", '/img/', 'https:', '//evil.example/part/a/b/',
    'https://evil.example' + img, '/img/a/' + gen + '/ https://evil.example/', '/part/a/b/ *'];
  for (const origin of [desk, phone]) {
    const parts = [narrow].concat(bads).map((b) => M.partBaseFor(b, origin));
    const imgs = [img].concat(bads).map((b) => M.imgBaseFor(b, origin));
    for (const p of parts) {
      for (const i of imgs) {
        const csp = M.cspFor(origin, i, p);
        const d = directives(csp);
        assert.deepEqual(Object.keys(d).sort(), ['default-src', 'font-src', 'img-src', 'style-src'], csp);
        assert.deepEqual(d['default-src'], ["'none'"], csp);
        assert.deepEqual(d['style-src'], ["'unsafe-inline'"], csp);
        assert.deepEqual(d['font-src'], ['data:'], csp);
        const want = (i === img ? [origin + img] : []).concat(p === narrow ? [origin + narrow] : [], ['data:']);
        assert.deepEqual(d['img-src'], want, csp);
        for (const sources of Object.values(d)) {
          for (const s of sources) {
            assert.ok(!/^[a-z][a-z0-9+.-]*:$/i.test(s) || s === 'data:', csp);
            assert.ok(!s.includes('*'), csp);
            assert.ok(s.startsWith("'") || s === 'data:' || s.startsWith(origin + '/'), csp);
          }
        }
      }
    }
  }
});

test('partBaseFor and imgBaseFor: two escaped segments that survive normalisation, else nothing, on the desk too', () => {
  for (const origin of [desk, phone]) {
    assert.equal(M.partBaseFor(narrow, origin), narrow);
    assert.equal(M.partBaseFor('/part/work/a(b)%2Fc+d=e:f@g!$&*~/', origin), '/part/work/a(b)%2Fc+d=e:f@g!$&*~/');
    for (const bad of ['/part/a/../../status/', '/part/a/./', '/part/a/%2e%2e/', '/part/a/%2E/', '/status/', '/part/a', '/part/a b/',
      "/part/a';/", '/part/a/b"/', '/part/a/b\\/', '/part/a/b;/', '/part/a/b,/', '/part/a/b%/', '/part/a/b%2/', '/part/a/b%zz/',
      '/part/a/b/c/', '/part/a/', '/part//b/', '/part/', 'https://evil.example/part/a/b/', '//evil.example/part/a/b/',
      '/PART/a/b/', '/part/a/b', ' /part/a/b/', '/part/a/b/ ', null, undefined, '', 7]) {
      assert.equal(M.partBaseFor(bad, origin), '', String(bad));
    }
    assert.equal(M.imgBaseFor(img, origin), img);
    assert.equal(M.imgBaseFor('/img/a%40b/' + gen + '/', origin), '/img/a%40b/' + gen + '/');
    for (const bad of ['/img/personal/' + gen.toUpperCase() + '/', '/img/personal/' + gen.slice(1) + '/', '/img/personal/' + gen + '0/',
      '/img/personal/' + gen, '/img/personal/' + gen + '/0', '/img/personal/x/' + gen + '/', '/img/' + gen + '/',
      '/img/../' + gen + '/', '/img/%2e%2e/' + gen + '/', '/img/a%2Fb/' + gen + '/'.replace('/', '') + 'x', '/img/a b/' + gen + '/',
      "/img/a'/" + gen + '/', '/part/personal/' + gen + '/', null, undefined, '']) {
      assert.equal(M.imgBaseFor(bad, origin), '', String(bad));
    }
  }
  // '%2F' is a segment's text, not a separator, and stays one segment.
  assert.equal(M.imgBaseFor('/img/a%2Fb/' + gen + '/', desk), '/img/a%2Fb/' + gen + '/');
});

test('imgBaseOf: the base every value names, ending in the generation', () => {
  const v = (n) => img + n;
  assert.equal(M.imgBaseOf({ 'https://a.example/1.png': v(0), 'https://a.example/2.png': v(7) }, gen), img);
  assert.equal(M.imgBaseOf({}, gen), '');
  assert.equal(M.imgBaseOf(null, gen), '');
  assert.equal(M.imgBaseOf({ a: v(0) }, 'cd'.repeat(32)), '');
  assert.equal(M.imgBaseOf({ a: v(0) }, gen.toUpperCase()), '');
  assert.equal(M.imgBaseOf({ a: v(0), b: '/img/other/' + gen + '/1' }, gen), '');
  assert.equal(M.imgBaseOf({ a: v(0), b: 3 }, gen), '');
  assert.equal(M.imgBaseOf({ a: gen }, gen), '');
  assert.equal(M.imgBaseOf({ a: '/img/personal/x' + gen + '/0' }, gen), '');
  // Inherited values are no values.
  assert.equal(M.imgBaseOf(Object.create({ a: '/img/x/' + gen + '/0' }), gen), '');
});

test('mappedPath: an own property, https, the base and a canonical decimal', () => {
  const u = 'https://cdn.example/logo.png';
  const map = (v) => ({ [u]: v });
  assert.equal(M.mappedPath(map(img + '0'), img, u), img + '0');
  assert.equal(M.mappedPath(map(img + '59'), img, u), img + '59');
  for (const bad of [img + '00', img + '01', img + '-1', img + '+1', img + '1x', img + '1 ', img, img + '1/2', img + '1?x', img + '1#x',
    img + '%31', img + '１', '/img/personal/' + 'cd'.repeat(32) + '/0', '/part/personal/m%40hostile.test/1', 'https://cdn.example/0',
    img.toUpperCase() + '0', 0, null, undefined, [img + '0'], { toString: () => img + '0' }]) {
    assert.equal(M.mappedPath(map(bad), img, u), null, String(bad));
  }
  assert.equal(M.mappedPath(map(img + '0'), '', u), null);
  assert.equal(M.mappedPath(null, img, u), null);
  assert.equal(M.mappedPath(Object.create({ [u]: img + '0' }), img, u), null);
  assert.equal(M.mappedPath({ ['http://cdn.example/logo.png']: img + '0' }, img, 'http://cdn.example/logo.png'), null);
  const long = 'https://cdn.example/' + 'x'.repeat(2048);
  assert.equal(M.mappedPath({ [long]: img + '0' }, img, long), null);
});

test('askable: an absolute https URL of at most 2,048 bytes as UTF-8', () => {
  const at = (n, ch) => 'https://a.example/' + ch.repeat(n);
  assert.ok(M.askable('https://a.example/x.png'));
  assert.ok(M.askable('HTTPS://A.example/x.png'));
  assert.ok(M.askable(at(2048 - 18, 'x')));
  assert.ok(!M.askable(at(2048 - 17, 'x')));
  assert.ok(M.askable(at((2048 - 18) / 2, 'é')));
  assert.ok(!M.askable(at((2048 - 18) / 2 + 1, 'é')));
  for (const bad of ['http://a.example/x.png', '//a.example/x.png', '/img/x/0', 'data:image/png;base64,AA', 'cid:a', 'https:x', 'https://', null, 3]) {
    assert.ok(!M.askable(bad), String(bad));
  }
});

test('imagesToAsk and imagesLabel: auto asks for what has no entry, a click for all but final', () => {
  const failed = { b: 'final', c: 'retry', d: 'other' };
  assert.deepEqual(M.imagesToAsk(['a', 'b', 'c', 'd'], failed, true), ['a']);
  assert.deepEqual(M.imagesToAsk(['a', 'b', 'c', 'd'], failed, false), ['a', 'c', 'd']);
  assert.deepEqual(M.imagesToAsk(['toString', 'a'], {}, true), ['toString', 'a']);
  assert.deepEqual(M.imagesToAsk(['a'], null, true), ['a']);
  assert.deepEqual(M.imagesToAsk(undefined, failed, false), []);
  assert.equal(M.imagesLabel(1), 'Load 1 image');
  assert.equal(M.imagesLabel(7), 'Load 7 images');
});

test('imageBatches: at most 100 URLs and 60 KiB of JSON a batch, in order', () => {
  const urls = Array.from({ length: 250 }, (_, i) => 'https://a.example/' + i);
  const b = M.imageBatches(urls);
  assert.deepEqual(b.map((x) => x.length), [100, 100, 50]);
  assert.deepEqual([].concat(...b), urls);
  const big = Array.from({ length: 100 }, (_, i) => 'https://a.example/' + i + '/' + 'é'.repeat(1000));
  const bb = M.imageBatches(big);
  assert.ok(bb.length > 1);
  assert.deepEqual([].concat(...bb), big);
  for (const x of bb) assert.ok(Buffer.byteLength(JSON.stringify(x)) <= 60 * 1024, String(Buffer.byteLength(JSON.stringify(x))));
  // A control character's JSON escape counts as the six bytes it is.
  const ctl = Array.from({ length: 30 }, (_, i) => 'https://a.example/' + i + '\u0001'.repeat(600));
  for (const x of M.imageBatches(ctl)) assert.ok(Buffer.byteLength(JSON.stringify(x)) <= 60 * 1024);
  assert.deepEqual(M.imageBatches([]), []);
});

// The bound is the whole request's: thirty URLs of 2,044 bytes fit the
// array alone, and the envelope pushes them over.
test('imageBatches: 60 KiB of the whole request, its envelope included', () => {
  const env = { gen: 'a'.repeat(64), part: 12, auto: true, retry: true };
  const urls = Array.from({ length: 30 }, (_, i) => 'https://a.example/' + String(i).padStart(2, '0') + 'x'.repeat(2044 - 20));
  assert.ok(Buffer.byteLength(JSON.stringify(urls)) <= 60 * 1024);
  assert.ok(Buffer.byteLength(JSON.stringify(Object.assign({ urls }, env))) > 60 * 1024);
  const b = M.imageBatches(urls, env);
  assert.ok(b.length > 1);
  assert.deepEqual([].concat(...b), urls);
  for (const x of b) {
    const n = Buffer.byteLength(JSON.stringify(Object.assign({ urls: x }, env)));
    assert.ok(n <= 60 * 1024, String(n));
  }
});

test('keepFinal: an earlier final stays unless the answer maps or names it', () => {
  assert.deepEqual(M.keepFinal({ a: 'final', b: 'retry', c: 'final', d: 'final' }, { c: 'retry', e: 'final' }, { d: '/img/x/0' }),
    { c: 'retry', e: 'final', a: 'final' });
  assert.deepEqual(M.keepFinal(null, { a: 'retry' }, null), { a: 'retry' });
  assert.deepEqual(M.keepFinal({ a: 'final' }, undefined, {}), { a: 'final' });
  // Own properties only.
  const proto = Object.create({ inherited: 'final' });
  assert.deepEqual(M.keepFinal(proto, {}, {}), {});
  assert.deepEqual(M.keepFinal({ toString: 'final' }, {}, {}), { toString: 'final' });
});

// cssImageStrings: only url()'s argument and an image-set() candidate.
test('cssImageStrings: what loads as an image, and nothing that is text', () => {
  const strs = (v) => M.cssImageStrings(v).map((t) => t[2]);
  const table = [
    ['url("https://cdn.example/icon") "https://example.org/page"', ['https://cdn.example/icon']],
    ['"https://example.org/page" url("https://cdn.example/icon")', ['https://cdn.example/icon']],
    ['image-set("a.png" 1x, url("b.png") 2x)', ['a.png', 'b.png']],
    ['-webkit-image-set("a.png" 1x, "b.png" 2x)', ['a.png', 'b.png']],
    ['IMAGE-SET("a.png" 1x)', ['a.png']],
    ['image-set("a.png" type("image/png"))', ['a.png']],
    ['x-image-set("a.png" 1x)', []],
    ['image-set(linear-gradient(red, blue) 1x, "a.png" 2x)', ['a.png']],
    ['cross-fade(url("a.png"), url("b.png"))', ['a.png', 'b.png']],
    ['image("a.png")', []],
    ['counter(x) "url(\\"no\\")"', []],
    ["url('single')", ['single']],
    ['url("a\\"b")', ['a\\"b']],
    ['url("a\\\\") "b"', ['a\\\\']],
    ['"text" url("a") "more" url("b")', ['a', 'b']],
    ['', []],
    ['url(', []],
    ['url("open', ['open']],
    [')))url("a")', ['a']],
  ];
  for (const [v, want] of table) assert.deepEqual(strs(v), want, v);
  // Each span is the whole token, quotes and all.
  for (const [s, e, t] of M.cssImageStrings('content: url("x") "y"; b: image-set("z" 1x)')) {
    assert.ok(/^["']/.test('content: url("x") "y"; b: image-set("z" 1x)'.slice(s, e)), t);
  }
});

// Random values built from tokens, against a reference that knows each
// token: a string loads as an image only where the innermost function,
// named by the identifier run before its "(", is url or an image-set.
test('cssImageStrings: random token strings against a reference', () => {
  const tokens = [['fn', 'url('], ['fn', 'image-set('], ['fn', '-webkit-image-set('], ['fn', 'type('], ['fn', 'var('],
    ['close', ')'], ['str', '"a"'], ['str', "'b'"], ['str', '"c\\"d"'], ['str', "'e\\\\'"], ['sep', ' '], ['sep', ','],
    ['ident', '1x'], ['ident', 'x'], ['ident', 'content'], ['ident', '-'], ['fn', '(']];
  let seed = 7;
  const rnd = (n) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % n; };
  for (let trial = 0; trial < 3000; trial++) {
    let v = '', run = '';
    const stack = [], want = [];
    for (let k = rnd(24); k >= 0; k--) {
      const [kind, text] = tokens[rnd(tokens.length)];
      if (kind === 'fn') {
        stack.push((run + text.slice(0, -1)).toLowerCase());
        run = '';
      } else if (kind === 'close') {
        stack.pop();
        run = '';
      } else if (kind === 'str') {
        const top = stack[stack.length - 1];
        if (top === 'url' || top === 'image-set' || top === '-webkit-image-set') want.push([v.length, v.length + text.length, text.slice(1, -1)]);
        run = '';
      } else if (kind === 'ident') {
        run += text;
      } else {
        run = '';
      }
      v += text;
    }
    assert.deepEqual(M.cssImageStrings(v), want, v);
  }
});

test('cssImageStrings: linear in runs of parentheses, names, quotes and escapes', () => {
  const n = 300000;
  for (const v of ['('.repeat(n), 'a('.repeat(n / 2), 'url('.repeat(n / 4), 'a'.repeat(n) + '(', ')'.repeat(n),
    '"'.repeat(n), '\\'.repeat(n), 'url("' + '\\"'.repeat(n / 2), 'image-set(' + '"a" 1x,'.repeat(n / 8) + ')']) {
    const t = process.hrtime.bigint();
    M.cssImageStrings(v);
    const ms = Number(process.hrtime.bigint() - t) / 1e6;
    assert.ok(ms < 500, v.slice(0, 20) + ': ' + ms + 'ms');
  }
});

// Every spelling of the app's own origin is the app; anything else isn't.
test('appLink: the app origin however spelled, on the desk and the phone', () => {
  const same = {
    [desk]: ['http://pneu.localhost:7317/attention/personal/x', 'HTTP://PNEU.LOCALHOST:7317/', 'http://Pneu.Localhost.:7317/status',
      'http://pneu.localhost..:7317/', 'http://user:pw@pneu.localhost:7317/', 'http://pneu%2Elocalhost:7317/t/personal/x',
      'http://pneu%2elocalhost:7317', ' http://pneu.localhost:7317/ ', 'http://pneu.local\thost:7317/', 'http://pneu.localhost\n:7317/',
      'http://pneu.localhost:07317/'],
    [phone]: ['https://host.tailnet-example.ts.net:7321/', 'https://HOST.tailnet-example.ts.net.:7321/attention/x/y',
      'https://u@host.tailnet-example.ts.net:7321/', 'https://host%2Etailnet-example.ts.net:7321/'],
    'https://pneu.example': ['https://pneu.example/', 'https://pneu.example:443/x', 'https://PNEU.example./'],
  };
  const other = {
    [desk]: ['https://pneu.localhost:7317/', 'http://pneu.localhost:7318/', 'http://pneu.localhost/', 'http://other.localhost:7317/',
      'https://example.com/', 'mailto:me@pneu.localhost', '/status', '//pneu.localhost:7317/', 'not a url'],
    [phone]: ['http://host.tailnet-example.ts.net:7321/', 'https://host.tailnet-example.ts.net/', 'https://other.tailnet-example.ts.net:7321/'],
  };
  for (const [origin, urls] of Object.entries(same)) for (const u of urls) assert.equal(M.appLink(u, origin), true, origin + ' ' + JSON.stringify(u));
  for (const [origin, urls] of Object.entries(other)) for (const u of urls) assert.equal(M.appLink(u, origin), false, origin + ' ' + JSON.stringify(u));
});

// cleanLink (docs/trackers.md step 3): unwrap at most twice, strip by
// text, recheck; the link exactly as written whenever anything fails.
const R = M.shippedTrackers();
const LINK_OK = /^(?:https?:\/\/|mailto:)/i;
const frameOK = (origin) => (u) => LINK_OK.test(u.trim()) && !M.appLink(u, origin);
const clean = (raw, ok = frameOK(desk)) => M.cleanLink(raw, R, ok);
const enc = encodeURIComponent;
const amazon = (target, rest = '') => 'https://www.amazon.com/gp/r.html?C=ABC&U=' + target + '&H=XYZ' + rest;
const ses = (segment) => 'https://abc123.r.us-east-1.awstrack.me/L0/' + segment + '/1/0100018c-aaaa/sig=';
const cuda = (target) => 'https://linkprotect.cudasvc.com/url?a=' + target + '&c=E,1,abc&typo=1';
const same = (raw, ok) => assert.deepEqual(clean(raw, ok), { url: raw, stripped: [], unwrapped: null }, JSON.stringify(raw));

test('cleanLink: the three unwrap rules', () => {
  assert.deepEqual(clean(amazon(enc('https://shop.example/item?id=7'))), { url: 'https://shop.example/item?id=7', stripped: [], unwrapped: 'www.amazon.com' });
  assert.deepEqual(clean(ses('https:%2F%2Fshop.example%2Forder%3Fn=1')), { url: 'https://shop.example/order?n=1', stripped: [], unwrapped: 'awstrack.me' });
  // Barracuda writes lowercase escapes.
  assert.deepEqual(clean(cuda('https%3a%2f%2fshop.example%2fdeal')), { url: 'https://shop.example/deal', stripped: [], unwrapped: 'linkprotect.cudasvc.com' });
  // http: is a link like any other; the destination's own query and
  // fragment come with it.
  assert.equal(clean(amazon(enc('http://shop.example/a?b=1#c'))).url, 'http://shop.example/a?b=1#c');
  // Unwrap, then strip what the destination carries.
  assert.deepEqual(clean(amazon(enc('https://shop.example/x?utm_source=amz&k=1'))), { url: 'https://shop.example/x?k=1', stripped: ['utm_source'], unwrapped: 'www.amazon.com' });
  // The host is the parser's: case, a trailing dot, a subdomain.
  assert.equal(clean('https://WWW.Amazon.COM./x?U=' + enc('https://shop.example/')).url, 'https://shop.example/');
  // A rule whose parameter or prefix isn't there doesn't apply: the link
  // is still stripped.
  assert.deepEqual(clean('https://www.amazon.com/dp/B0?utm_source=a&ref=b'), { url: 'https://www.amazon.com/dp/B0?ref=b', stripped: ['utm_source'], unwrapped: null });
  assert.deepEqual(clean('https://x.awstrack.me/L1/' + enc('https://shop.example/') + '?utm_medium=e'), { url: 'https://x.awstrack.me/L1/' + enc('https://shop.example/'), stripped: ['utm_medium'], unwrapped: null });
  // The parameter's name is compared exactly, undecoded.
  same('https://www.amazon.com/x?u=' + enc('https://shop.example/'));
  same('https://www.amazon.com/x?%55=' + enc('https://shop.example/'));
  // Not a rule's host.
  same('https://amazon.com/x?U=' + enc('https://shop.example/'));
  same('https://www.amazon.com.evil.example/x?U=' + enc('https://shop.example/'));
});

test('cleanLink: a candidate that fails any test leaves the link as written, strip included', () => {
  const fails = [
    'javascript%3Atop.__pwned%3D1', 'data%3Atext%2Fhtml%2C%3Cb%3Ex', 'mailto%3Aa%40shop.example', '%2Fstatus', '%2F%2Fshop.example%2F',
    'shop.example%2Fx', 'ftp%3A%2F%2Fshop.example%2F', '', 'https%3A', 'https%3A%2F%2F',
    // Double-encoded: one decode leaves no URL, and there is never a second.
    'https%253A%252F%252Fshop.example%252F',
    // Control characters and whitespace, encoded.
    enc('https://shop.example/\nx'), enc('https://shop.example/\tx'), enc('https://shop.example/ x'), enc('https://shop.example/ x'),
    enc('https://shop.example/ x'), enc(' https://shop.example/'), enc('https://shop.example/\u0000'), enc('https://shop.example/\u007f'),
    // Malformed escapes.
    'https%3A%2F%2Fshop.example%2F%E0%A4%A', '%ZZ',
    // The app's own origin, however spelled.
    enc(desk + '/status'), enc('HTTP://PNEU.LOCALHOST.:7317/'), enc('http://u@pneu.localhost:7317/'),
    // Unparseable.
    enc('https://[::1/'), enc('https://shop.example:99999/'),
  ];
  for (const t of fails) {
    same(amazon(t, '&utm_source=x'));
    same(cuda(t) + '&utm_source=x');
  }
  for (const t of ['javascript:x', 'data:text%2Fhtml,x', enc(desk + '/status'), 'https%253A%252F%252Fshop.example', '%2Fstatus', '']) {
    same(ses(t) + '?utm_source=x');
  }
  // The parameter twice, or given without a value.
  same('https://www.amazon.com/x?U=' + enc('https://a.example/') + '&U=' + enc('https://b.example/') + '&utm_source=x');
  same('https://www.amazon.com/x?U&utm_source=x');
  same('https://www.amazon.com/x?U=&utm_source=x');
  // One decode: %2520 stays %20, never a space.
  assert.equal(clean(amazon(enc('https://shop.example/a%20b'))).url, 'https://shop.example/a%20b');
  // '+' is left alone.
  assert.equal(clean(amazon('https%3A%2F%2Fshop.example%2F%3Fq%3Da+b')).url, 'https://shop.example/?q=a+b');
  // The consumer's own check decides: here a stricter one refuses the target.
  const onlyShop = (u) => /^https:\/\/www\.amazon\.com\//.test(u);
  same(amazon(enc('https://shop.example/')) + '&utm_source=x', onlyShop);
});

test('cleanLink: at most two unwraps, the third level left as the second result', () => {
  const inner = ses(enc('https://shop.example/deep?utm_source=s&k=2'));
  const two = amazon(enc(inner));
  const three = cuda(enc(two));
  // Two levels: both unwrapped, then the destination stripped.
  assert.deepEqual(clean(two), { url: 'https://shop.example/deep?k=2', stripped: ['utm_source'], unwrapped: 'www.amazon.com' });
  // Three: the Barracuda and Amazon wrappers go; SES's stays as Amazon's
  // value gave it, its own query (none) stripped of nothing.
  assert.deepEqual(clean(three), { url: inner, stripped: [], unwrapped: 'linkprotect.cudasvc.com' });
  // A second level that fails leaves the first untouched too.
  same(cuda(enc(amazon('javascript%3Ax'))));
  same(cuda(enc(amazon(enc('https://a.example/')) + '&U=' + enc('https://b.example/'))));
});

test('cleanLink: strip is text, the rest byte for byte, the fragment never read', () => {
  const signed = 'https://shop.example/p?utm_source=news&sig=Ab%2Bc%3D%3D&utm_medium=email&x=a+b&e=%7e&&k#frag?utm_campaign=z&utm_x=1';
  assert.deepEqual(clean(signed), {
    url: 'https://shop.example/p?sig=Ab%2Bc%3D%3D&x=a+b&e=%7e&&k#frag?utm_campaign=z&utm_x=1',
    stripped: ['utm_source', 'utm_medium'], unwrapped: null,
  });
  // An emptied query loses its '?'; the fragment stays.
  assert.equal(clean('https://shop.example/p?utm_source=a&utm_medium=b#top').url, 'https://shop.example/p#top');
  assert.equal(clean('https://shop.example/p?utm_source=a').url, 'https://shop.example/p');
  assert.equal(clean('https://shop.example/p?utm_source').url, 'https://shop.example/p');
  // Case-sensitive and undecoded: these stay.
  same('https://shop.example/p?UTM_source=a&utm%5Fsource=b&xutm_source=c');
  // A '?' after the '#' is the fragment's.
  same('https://shop.example/p#a?utm_source=x');
  // Nothing to strip, no query, a bare '?'.
  same('https://shop.example/p?q=1');
  same('https://shop.example/p');
  same('https://shop.example/p?');
  // What the parser trims goes; anything it would drop or encode inside
  // leaves the link alone.
  assert.equal(clean('  https://shop.example/?utm_x=1\n').url, 'https://shop.example/');
  same('https://shop.example/?utm_x=1&a=b\tc');
  same('https://shop.example/?utm_x=1&a=b c');
  // Only http(s).
  same('mailto:a@shop.example?subject=hi&utm_source=x');
  same('ftp://shop.example/?utm_source=x');
  same('HTTPS:shop.example/?utm_source=x');
  // Uppercase scheme is still http(s).
  assert.equal(clean('HTTPS://shop.example/?utm_source=x&a=1').url, 'HTTPS://shop.example/?a=1');
});

test('cleanLink: the recheck, and inputs that are no link', () => {
  // A result the consumer refuses is the link as written.
  same('https://shop.example/?utm_source=x', () => false);
  // The app's own origin on the phone too.
  same(amazon(enc(phone + '/status')), frameOK(phone));
  assert.equal(clean(amazon(enc(phone + '/status'))).url, phone + '/status', 'on the desk it is another host');
  assert.deepEqual(M.cleanLink(null, R, () => true), { url: null, stripped: [], unwrapped: null });
  assert.deepEqual(M.cleanLink('https://shop.example/?utm_x=1', null, () => true), { url: 'https://shop.example/?utm_x=1', stripped: [], unwrapped: null });
});

// A sender's href is cleaned synchronously in the app document: each step
// is linear in its length. A quadratic scan of 300,000 characters takes
// tens of seconds; the bound is far under that and far over a linear one.
test('cleanLink: linear in the href, a long run of spaces or dots inside included', () => {
  const n = 300000, bound = 2000;
  const timed = (raw, ok) => {
    const t = Date.now();
    const got = clean(raw, ok);
    const ms = Date.now() - t;
    assert.ok(ms < bound, ms + 'ms for ' + raw.length + ' characters');
    return got;
  };
  // Spaces inside: the trim must not retry at each one; then refused.
  const spaced = 'https://shop.example/a' + ' '.repeat(n) + 'b?utm_source=x';
  assert.equal(timed(spaced).url, spaced);
  assert.equal(timed(' '.repeat(n) + spaced + ' '.repeat(n)).url, ' '.repeat(n) + spaced + ' '.repeat(n));
  // A host of empty labels reaches unwrap's matcher and appLink.
  const dotted = 'https://a' + '.'.repeat(n) + 'b/p?utm_source=x&k=1';
  assert.equal(timed(dotted).url, 'https://a' + '.'.repeat(n) + 'b/p?k=1');
  const trailing = 'https://shop.example' + '.'.repeat(n) + '/p?utm_source=x';
  assert.equal(timed(trailing).url, 'https://shop.example' + '.'.repeat(n) + '/p');
});

// actions.js ldURL refuses U+0080 to U+009F; the frame's cleaning must
// agree, so the same wrapper is cleaned by both or neither.
test('cleanLink: a C1 control anywhere leaves the link as written', () => {
  for (const cp of [0x80, 0x85, 0x9f]) {
    const c = String.fromCharCode(cp);
    same('https://shop.example/a' + c + 'b?utm_source=x');
    same(amazon(enc('https://shop.example/a' + c + 'b')));
    same(amazon(enc('https://shop.example/')) + c + '&utm_source=x');
  }
  // The neighbours of the range are not controls.
  assert.equal(clean('https://shop.example/a b?utm_source=x').url, 'https://shop.example/a b?utm_source=x', 'NBSP is \\s');
  assert.equal(clean('https://shop.example/a¡b?utm_source=x').url, 'https://shop.example/a¡b');
});

// The scans of a sender's attributes and CSS. Each test states the
// equivalence with the regex it replaced by running that regex here, on a
// table and on seeded random strings over the characters it cares about.
function random(seed) {
  let x = seed;
  return (k) => {
    x = (Math.imul(x, 1103515245) + 12345) >>> 0;
    return (x >>> 8) % k;
  };
}
function strings(alphabet, count, max, seed) {
  const r = random(seed), out = [];
  for (let i = 0; i < count; i++) {
    let s = '';
    for (let n = r(max + 1); n > 0; n--) s += alphabet[r(alphabet.length)];
    out.push(s);
  }
  return out;
}
const SPACES = [' ', '\t', '\n', '\f', '\r', '\v', ' ', ' ', '　', '﻿'];

// Bound each at 300,000 characters: a quadratic scan of that takes tens of
// seconds; the bound is far under that and far over a linear one.
function linear(name, f) {
  const t = Date.now();
  const got = f();
  const ms = Date.now() - t;
  assert.ok(ms < 2000, name + ': ' + ms + 'ms');
  return got;
}
const N = 300000;

test('attrLength: the language and number of the old LEN_ATTR', () => {
  const OLD = /^\s*(\d*\.?\d+)\s*(?:px)?\s*$/i;
  const old = (v) => { const m = OLD.exec(v || ''); return m ? parseFloat(m[1]) : null; };
  const table = ['1', ' 1 ', '1px', '1 px', '1PX', '1pX', '.5', '0.5px', '5.', '1e3', '1 p x', '1pxx',
    '', 'px', '+1', '-1', '\t1\n', '\n 2px \t', '1.2.3', '..5', '1..5', '0', '00.000', ' .5 PX ',
    '1 px', '﻿3 ', 'x1', '1 x', '1px px', null, undefined];
  for (const v of table) assert.equal(M.attrLength(v), old(v), JSON.stringify(v));
  // Every UTF-16 code unit around, between and in place of the parts.
  for (let c = 0; c < 0x10000; c++) {
    const ch = String.fromCharCode(c);
    for (const v of [ch + '1' + ch, '1' + ch + 'px', '1px' + ch, ch, '1' + ch + '5'])
      assert.equal(M.attrLength(v), old(v), JSON.stringify(v));
  }
  for (const v of strings(['1', '0', '.', 'p', 'P', 'x', 'X', 'e', '-', ...SPACES], 50000, 9, 1))
    assert.equal(M.attrLength(v), old(v), JSON.stringify(v));
});

test('attrLength: linear in a long run of digits or spaces', () => {
  assert.equal(linear('digits', () => M.attrLength('1'.repeat(N) + 'x')), null);
  assert.equal(linear('digits after a dot', () => M.attrLength('.' + '1'.repeat(N) + 'x')), null);
  assert.equal(linear('spaces before px', () => M.attrLength('1' + ' '.repeat(N) + 'x')), null);
  assert.equal(linear('spaces around', () => M.attrLength(' '.repeat(N) + '1' + ' '.repeat(N) + 'px' + ' '.repeat(N))), 1);
});

test('htmlTrim: what the old ASCII-whitespace replace left', () => {
  const old = (s) => s.replace(/^[\t\n\f\r ]+|[\t\n\f\r ]+$/g, '');
  const table = ['', ' ', 'a', ' a ', '\t\n\f\r a b \r\f\n\t', '\va\v', ' a ', '   '];
  for (const s of table) assert.equal(M.htmlTrim(s), old(s), JSON.stringify(s));
  for (const s of strings(['a', ' ', '\t', '\n', '\f', '\r', '\v', ' '], 20000, 8, 2))
    assert.equal(M.htmlTrim(s), old(s), JSON.stringify(s));
  const spaced = 'application/' + ' '.repeat(N) + 'ld+json';
  assert.equal(linear('inner spaces', () => M.htmlTrim(spaced)), spaced);
});

test('cidTarget: what the old regex took, and linear', () => {
  const OLD = /^\s*cid:\s*<?([^>\s]*)>?\s*$/i;
  const cids = { a: '/part/a', 'a b': '/part/ab', '<a': '/part/lt', 'a@b': '/part/at' };
  const old = (raw) => {
    const m = OLD.exec(raw);
    if (!m) return undefined;
    let dec = m[1];
    try { dec = decodeURIComponent(m[1]); } catch (e) { /* keep raw */ }
    return Object.hasOwn(cids, m[1]) ? cids[m[1]] : Object.hasOwn(cids, dec) ? cids[dec] : null;
  };
  const table = ['cid:a', ' CID: <a> ', 'cid:<a', 'cid:a>', 'cid:<<a', 'cid:a%20b', 'cid:a%40b', 'cid:', 'cid: ',
    'cid:a b', 'cid:<a>>', 'xcid:a', 'cid:%', null, undefined];
  for (const s of table) assert.equal(M.cidTarget(s, cids), old(s), JSON.stringify(s));
  for (const s of strings(['cid:', 'CiD:', 'a', '<', '>', '%', 'b', ...SPACES], 50000, 7, 3))
    assert.equal(M.cidTarget(s, cids), old(s), JSON.stringify(s));
  assert.equal(linear('spaces then junk', () => M.cidTarget('cid:' + ' '.repeat(N) + 'x y', cids)), undefined);
  assert.equal(linear('spaces', () => M.cidTarget(' '.repeat(N) + 'cid:' + ' '.repeat(N) + 'a' + ' '.repeat(N), cids)), '/part/a');
});

test('parseSrcset: the old tokenizer, and linear in a run of commas', () => {
  const old = (s) => {
    const out = [];
    let i = 0;
    const n = s.length;
    while (i < n) {
      while (i < n && /[\s,]/.test(s[i])) i++;
      if (i >= n) break;
      const start = i;
      while (i < n && !/\s/.test(s[i])) i++;
      let url = s.slice(start, i), desc = '';
      if (/,+$/.test(url)) {
        url = url.replace(/,+$/, '');
      } else {
        const d = i;
        while (i < n && s[i] !== ',') i++;
        desc = s.slice(d, i).trim();
      }
      out.push({ url, desc });
    }
    return out;
  };
  const table = ['a.png 1x, b.png 2x', 'a.png,b.png', 'a,,, b', 'data:x,y 1x', ',,,', 'a 1x,,b'];
  for (const s of table) assert.deepEqual(M.parseSrcset(s), old(s), JSON.stringify(s));
  for (const s of strings(['a', ',', ' ', '\t', '1x', ' '], 20000, 10, 4))
    assert.deepEqual(M.parseSrcset(s), old(s), JSON.stringify(s));
  assert.deepEqual(linear('commas inside', () => M.parseSrcset('a' + ','.repeat(N) + 'b 1x')), [{ url: 'a' + ','.repeat(N) + 'b', desc: '1x' }]);
  assert.deepEqual(linear('commas at the end', () => M.parseSrcset('a' + ','.repeat(N))), [{ url: 'a', desc: '' }]);
});

test('rewriteCssCids: what the old global replace did, and linear', () => {
  const cids = { a: '/part/a', 'a(b': '/part/"q"', 'x': '/part/x' };
  const ctx = { cids };
  const old = (css) => css.replace(/url\(\s*(['"]?)\s*cid:([^'")\s]*)\s*\1\s*\)/gi, (_, q, id) => {
    const t = M.cidTarget('cid:' + id, cids);
    return t ? 'url("' + String(t).replace(/["\\\n]/g, '') + '")' : 'none';
  });
  const table = ['background:url(cid:a)', 'url( "cid:a" )', "URL('CID:x')", 'url("cid:a\')', 'url(cid:a"))',
    'url(cid:a(b))', 'url("cid:url(cid:x)', 'url(cid:nope) url(cid:a)', 'url(\t\ncid:a\f)', 'url(cid:a', 'uʀl(cid:a)'];
  for (const s of table) assert.equal(M.rewriteCssCids(s, ctx), old(s), JSON.stringify(s));
  for (const s of strings(['url(', 'URL(', 'cid:', 'CiD:', 'a', 'x', '(', ')', '"', "'", ' ', '\t', ' ', ';'], 100000, 9, 5))
    assert.equal(M.rewriteCssCids(s, ctx), old(s), JSON.stringify(s));
  const repeated = 'url(cid:'.repeat(N / 8);
  assert.equal(linear('url(cid: repeated', () => M.rewriteCssCids(repeated, ctx)), repeated);
  const quoted = 'url("cid:' + 'url(cid:'.repeat(N / 8) + ' '.repeat(N) + 'x';
  assert.equal(linear('url(cid: repeated, then spaces', () => M.rewriteCssCids(quoted, ctx)), quoted);
  const spaced = 'url(' + ' '.repeat(N) + 'x) url(cid:x' + ' '.repeat(N) + 'y)';
  assert.equal(linear('spaces', () => M.rewriteCssCids(spaced, ctx)), spaced);
});

test('cssLength: the language and number of the old LEN_CSS', () => {
  const OLD = /^(\d*\.?\d+)px$/;
  const old = (v) => { const m = OLD.exec(v || ''); return m ? parseFloat(m[1]) : null; };
  const table = ['1px', '0px', '.5px', '0.5px', '5.px', '1.2.3px', '..5px', '1..5px', '1PX', '1 px', ' 1px', '1px ', 'px', '',
    '1e3px', '-1px', '+1px', '00.000px', '1', 'var(--x)', null, undefined];
  for (const v of table) assert.equal(M.cssLength(v), old(v), JSON.stringify(v));
  for (const v of strings(['1', '0', '.', 'p', 'x', 'X', 'e', '-', ' '], 50000, 9, 7))
    assert.equal(M.cssLength(v), old(v), JSON.stringify(v));
});

// The old expression's two optional runs of digits met over the same
// characters: a width of many digits before a var() took it quadratic
// time. Bound at 300,000 digits, which it takes tens of seconds over.
test('cssLength: linear in a long run of digits', () => {
  assert.equal(linear('digits', () => M.cssLength('1'.repeat(N) + 'x')), null);
  assert.equal(linear('digits after a dot', () => M.cssLength('.' + '1'.repeat(N) + 'x')), null);
  assert.equal(linear('digits, a dot, digits', () => M.cssLength('1'.repeat(N) + '.' + '1'.repeat(N) + 'p')), null);
  assert.equal(linear('digits then px', () => M.cssLength('1'.repeat(N) + 'px')), parseFloat('1'.repeat(N)));
});

test('attribution: the language of the old ATTRIBUTION', () => {
  const OLD = /(?:wrote|[ée]crit|schrieb[^:]*|escribi[óo]|scritto|schreef|escreveu)\s*:$/i;
  const table = ['On Mon, Ann wrote:', 'Ann wrote :', 'Ann wrote\n:', 'Ann WROTE:', 'Ann wrote: ', 'Ann wrote', 'wrote:', ':',
    '', 'Ann a écrit :', 'Ann a ÉCRIT:', 'Ann a ecrit :', 'Am Mo. schrieb Ann <a@b>:', 'Am Mo. schrieb Ann: x:', 'schrieb:',
    'SCHRIEB x:', 'schrieb x: y:', 'schreef:', 'escribió:', 'ESCRIBIO :', 'escribiö:', 'ha scritto:', 'escreveu:', 'wrote x:',
    'wrotewrote:', 'xwrote:', 'wrote::', 'wrote :\t', 'Ann wrote\u00a0:', 'Ann wrote\u2028:', 'a:schrieb:', 'schrieb\n\nx\n:'];
  for (const s of table) assert.equal(M.attribution(s), OLD.test(s), JSON.stringify(s));
  for (const s of strings(['wrote', 'écrit', 'schrieb', 'escribió', 'scritto', 'schreef', 'escreveu', 'WROTE', 'Schrieb',
    ':', ' ', '\t', '\n', ' ', 'x', 'e', 'o', 'é', 'ó'], 100000, 8, 8))
    assert.equal(M.attribution(s), OLD.test(s), JSON.stringify(s));
});

// schrieb's [^:]* and \s* both took the whitespace after it, at every
// start: cubic, 1.6s at 6,400 characters. Bound at 600,000 and more.
test('attribution: linear in runs of the words and of whitespace', () => {
  assert.equal(linear('schrieb repeated, then spaces', () => M.attribution('schrieb'.repeat(N / 7) + ' '.repeat(N) + 'x')), false);
  assert.equal(linear('schrieb repeated, then spaces and a colon', () => M.attribution('schrieb'.repeat(N / 7) + ' '.repeat(N) + ':')), true);
  assert.equal(linear('wrote repeated, then spaces', () => M.attribution('wrote '.repeat(N / 6) + ' '.repeat(N) + 'x:')), false);
  assert.equal(linear('spaces, then wrote', () => M.attribution(' '.repeat(N) + 'wrote' + ' '.repeat(N) + ':')), true);
  assert.equal(linear('colons', () => M.attribution(':'.repeat(N))), false);
});
