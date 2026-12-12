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
