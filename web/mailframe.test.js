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

test('the desk frame: parts and data:, https: only with remote images', () => {
  assert.equal(M.cspFor(desk, false, narrow, false),
    "default-src 'none'; img-src " + desk + narrow + " data:; style-src 'unsafe-inline'; font-src data:");
  assert.equal(M.cspFor(desk, true, narrow, false),
    "default-src 'none'; img-src " + desk + narrow + " data: https:; style-src 'unsafe-inline'; font-src data:");
  assert.equal(M.cspFor(desk, true, '/part/'),
    "default-src 'none'; img-src " + desk + "/part/ data: https:; style-src 'unsafe-inline'; font-src data:");
});

// The phone's frame names no scheme but data:, and no host but its own
// origin with the message's own part path, whatever else it is asked; with
// no valid prefix, nothing of the app's at all.
test('the phone frame: never a scheme source', () => {
  const bads = ['/part/a/../../status/', '/part/x y/', "/part/a/'; img-src https:/", undefined, '/part/', '/status/'];
  const bases = [narrow].concat(bads.map((b) => M.partBaseFor(b, phone, true)));
  for (const remote of [false, true, 'yes', 1]) {
    for (const base of bases) {
      const csp = M.cspFor(phone, remote, base, true);
      const d = directives(csp);
      assert.deepEqual(Object.keys(d).sort(), ['default-src', 'font-src', 'img-src', 'style-src'], csp);
      assert.deepEqual(d['default-src'], ["'none'"], csp);
      assert.deepEqual(d['style-src'], ["'unsafe-inline'"], csp);
      assert.deepEqual(d['font-src'], ['data:'], csp);
      assert.deepEqual(d['img-src'], base === narrow ? [phone + narrow, 'data:'] : ['data:'], csp);
      for (const sources of Object.values(d)) {
        for (const s of sources) {
          assert.ok(!/^(https?|wss?|blob|filesystem):$/i.test(s), csp);
          assert.ok(!s.includes('*'), csp);
          assert.ok(s === 'data:' || s.startsWith("'") || s === phone + narrow, s);
        }
      }
    }
  }
});

test('partBaseFor: a stable path under /part/, else /part/ on the desk and nothing on the phone', () => {
  for (const partsOnly of [false, true]) {
    assert.equal(M.partBaseFor(narrow, phone, partsOnly), narrow);
    for (const bad of ['/part/a/../../status/', '/status/', '/part/a', '/part/a b/', "/part/a';/", 'https://evil.example/part/', null, undefined, '']) {
      assert.equal(M.partBaseFor(bad, phone, partsOnly), partsOnly ? '' : '/part/', String(bad));
    }
  }
  // '/part/' itself, every account's parts, is no message's prefix: the
  // desk's fallback, nothing on the phone.
  assert.equal(M.partBaseFor('/part/', phone, false), '/part/');
  assert.equal(M.partBaseFor('/part/', phone, true), '');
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
