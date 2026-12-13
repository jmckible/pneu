// node --test web/trackers.test.js — the trackers table (web/static/trackers.js,
// docs/trackers.md) and mailframe.js's pure handling of it: the framing,
// the validator, host matching, and the blocked list the chip draws.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const M = require('./static/mailframe.js');

const FILE = path.join(__dirname, 'static/trackers.js');
const text = fs.readFileSync(FILE, 'utf8');

test('the framing: first line, last line, strict JSON between, required keys', () => {
  const lines = text.replace(/\n$/, '').split('\n');
  assert.equal(lines[0], 'Pneu.trackers =');
  assert.equal(lines[lines.length - 1], ';');
  const t = JSON.parse(lines.slice(1, -1).join('\n'));
  assert.deepEqual(Object.keys(t).sort(), ['pixels', 'redirectors', 'sources', 'strip', 'unwrap']);
  assert.deepEqual(M.trackersFromSource(text), t);
  // As a script it assigns the same table to an existing Pneu.
  const ctx = { Pneu: {} };
  vm.runInNewContext(text, ctx);
  assert.deepEqual(JSON.parse(JSON.stringify(ctx.Pneu.trackers)), t);
  assert.throws(() => M.trackersFromSource(text.replace('Pneu.trackers =', 'Pneu.trackers = ')), /framing/);
  assert.throws(() => M.trackersFromSource(text.replace(/;\n$/, '};\n')), /framing/);
  assert.throws(() => M.trackersFromSource(text.replace(/\n/g, '\r\n')), /CR/);
  assert.throws(() => M.trackersFromSource('Pneu.trackers =\n{"a": 1,}\n;\n'), SyntaxError);
});

test('the shipped table validates, and has what docs/trackers.md lists', () => {
  const t = M.trackersFromSource(text);
  const R = M.checkTrackers(t);
  assert.match(R.sources, /trackeval on the author's mail, 2026-12-13/);
  assert.deepEqual(t.strip, []);
  assert.deepEqual(t.unwrap, []);
  assert.ok(Object.isFrozen(R));
  assert.equal(M.shippedTrackers(), M.shippedTrackers());
  for (const h of ['ct.sendgrid.net', 'awstrack.me', 'klclick.com', 'hs-sales-engage.com', 'pstmrk.it', 'grvlnk.com',
    'link.mail.beehiiv.com', 'list-manage.com', 'sendgrid.net', 'mandrillapp.com', 'mailchi.mp']) {
    assert.ok(t.redirectors.includes(h), h);
  }
  // Every label entry is a name only; every former receipt host drops.
  const drops = t.pixels.filter((p) => p.drop).map((p) => p.host);
  for (const h of ['mltrk.io', 'r.superhuman.com', 't.yesware.com', 'pixel.watch', 't.sidekickopen#.com', 't.signauxdix.com',
    'open.convertkit-mail#.com', 'open.kit-mail#.com', 'eotrx.substackcdn.com', 'analytics.google.com']) {
    assert.ok(drops.includes(h), h);
  }
  for (const h of ['amazon.com', 'media-amazon.com', 'github.com', 'list-manage.com', 'cdn.exponea.com']) {
    const p = t.pixels.find((x) => x.host === h);
    assert.ok(p && !('drop' in p), h);
  }
});

test('matching: the host and its subdomains, # any run of digits, lowercased, trailing dots dropped', () => {
  const R = M.shippedTrackers();
  assert.deepEqual(R.pixel('mltrk.io'), { name: 'Mailtrack', drop: true });
  assert.deepEqual(R.pixel('A.B.MLTRK.IO.'), { name: 'Mailtrack', drop: true });
  assert.equal(R.pixel('notmltrk.io'), null);
  assert.equal(R.pixel('mltrk.io.evil.example'), null);
  for (const h of ['t.sidekickopen.com', 't.sidekickopen03.com', 't.sidekickopen123456.com', 'x.t.strk07.email']) {
    assert.deepEqual(R.pixel(h), { name: 'HubSpot Sales', drop: true }, h);
  }
  for (const h of ['t.sidekickopenx.com', 't.sidekickopen0a.com', 'tt.sidekickopen01.com', 't.sidekickopen01.co']) {
    assert.equal(R.pixel(h), null, h);
  }
  assert.deepEqual(R.pixel('open.convertkit-mail2.com'), { name: 'Kit', drop: true });
  assert.deepEqual(R.pixel('open.kit-mail.com'), { name: 'Kit', drop: true });
  // A label: named, removes nothing.
  assert.deepEqual(R.pixel('www.amazon.com'), { name: 'Amazon', drop: false });
  assert.deepEqual(R.pixel('m.media-amazon.com'), { name: 'Amazon', drop: false });
  assert.deepEqual(R.pixel('us1.list-manage.com'), { name: 'Mailchimp', drop: false });
  // The longest match wins.
  assert.deepEqual(R.pixel('mandrillapp.com'), { name: 'Mailchimp Transactional', drop: true });
  // Of two as long, the drop entry, whichever comes first.
  const tie = (pixels) => M.checkTrackers({ sources: 's', pixels, redirectors: ['r.example'], strip: [], unwrap: [] });
  const label = { host: 't1.example', name: 'Label' }, drop = { host: 't#.example', name: 'Drop', drop: true };
  assert.deepEqual(tie([label, drop]).pixel('x.t1.example'), { name: 'Drop', drop: true });
  assert.deepEqual(tie([drop, label]).pixel('x.t1.example'), { name: 'Drop', drop: true });
  assert.deepEqual(tie([label, drop]).pixel('t2.example'), { name: 'Drop', drop: true });
  assert.equal(R.redirector('u1.ct.sendgrid.net'), true);
  assert.equal(R.redirector('EXAMPLE.US1.LIST-MANAGE.COM.'), true);
  assert.equal(R.redirector('list-manage.com.evil.example'), false);
  assert.equal(R.redirector('click.example.com'), false);
});

test('the validator refuses anything but the table\'s exact shape', () => {
  const good = () => ({ sources: 's', pixels: [{ host: 'pixel.example', name: 'Example', drop: true }], redirectors: ['r.example'], strip: [], unwrap: [] });
  assert.ok(M.checkTrackers(good()));
  const bad = {
    missing: undefined,
    'not an object': [],
    'no sources': (() => { const t = good(); delete t.sources; return t; })(),
    'extra key': Object.assign(good(), { paths: [] }),
    'empty sources': Object.assign(good(), { sources: '' }),
    'long sources': Object.assign(good(), { sources: 'x'.repeat(2001) }),
    'pixels not array': Object.assign(good(), { pixels: {} }),
    'too many pixels': Object.assign(good(), { pixels: Array.from({ length: 513 }, (_, i) => ({ host: 'p' + i + '.example', name: 'P' })) }),
    'strip entry': Object.assign(good(), { strip: ['utm_*'] }),
    'unwrap entry': Object.assign(good(), { unwrap: [{ host: 'a.example', param: 'u' }] }),
    'pixel extra key': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'E', path: '/x' }] }),
    'drop false': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'E', drop: false }] }),
    'drop string': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'E', drop: 'true' }] }),
    'no name': Object.assign(good(), { pixels: [{ host: 'pixel.example' }] }),
    'markup name': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: '<b>E</b>' }] }),
    'long name': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'E'.repeat(41) }] }),
    'control name': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'E‮' }] }),
    'duplicate host': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'A' }, { host: 'pixel.example', name: 'B' }] }),
    'redirector not string': Object.assign(good(), { redirectors: [{ host: 'r.example' }] }),
    // An emptied table must not pass for one: it would let every pixel load.
    'no pixels': Object.assign(good(), { pixels: [] }),
    'no drop entry': Object.assign(good(), { pixels: [{ host: 'pixel.example', name: 'Example' }] }),
    'no redirectors': Object.assign(good(), { redirectors: [] }),
  };
  for (const h of ['example', 'EXAMPLE.com', '*.example.com', '.example.com', 'example.com.', 'a..example.com', '-a.example.com',
    'a#b#.example.com', '#.example.com', 't.#.example.com', 'example.c0m', '1.2.3.4', 'ex ample.com', 'exa_mple.com', 'example.com/x', 'xn--bcher-kva.example.c', 'a.' + 'b'.repeat(64) + '.com',
    'a.' + 'b.'.repeat(130) + 'com']) {
    bad['host ' + h] = Object.assign(good(), { pixels: [{ host: h, name: 'E' }] });
    bad['redirector ' + h] = Object.assign(good(), { redirectors: [h] });
  }
  for (const [why, t] of Object.entries(bad)) assert.throws(() => M.checkTrackers(t), /trackers\.js/, why);
  // A host with no own prototype is no plain object.
  assert.throws(() => M.checkTrackers(Object.assign(Object.create({ x: 1 }), good())), /no table/);
});

test('blockedList: named first, one per name; then hosts; at most 8; images counted', () => {
  const d = (host, name = null) => ({ host, name });
  const b = M.blockedList([
    d('tracker.example'), d('mltrk.io', 'Mailtrack'), d('t.sidekickopen01.com', 'HubSpot Sales'), d('tracker.example'),
    d('x.mltrk.io', 'Mailtrack'), d('t.strk02.email', 'HubSpot Sales'), d('t.strk03.email', 'HubSpot Sales'),
    d('t.strk04.email', 'HubSpot Sales'), d('t.strk04.email', 'HubSpot Sales'), d('t.strk05.email', 'HubSpot Sales'), d('other.test'),
  ]);
  assert.deepEqual(b, {
    blocked: [
      { name: 'Mailtrack', hosts: ['mltrk.io', 'x.mltrk.io'], hostsMore: 0, images: 2 },
      { name: 'HubSpot Sales', hosts: ['t.sidekickopen01.com', 't.strk02.email', 't.strk03.email'], hostsMore: 2, images: 6 },
      { name: null, hosts: ['tracker.example'], hostsMore: 0, images: 2 },
      { name: null, hosts: ['other.test'], hostsMore: 0, images: 1 },
    ],
    more: 0,
  });
  const many = M.blockedList(Array.from({ length: 11 }, (_, i) => d('h' + i + '.example')));
  assert.equal(many.blocked.length, 8);
  assert.equal(many.more, 3);
  assert.deepEqual(M.blockedList([]), { blocked: [], more: 0 });
});

test('the shared vectors: the same answers internal/imgproxy gives (testdata/trackers/vectors.json)', () => {
  const V = JSON.parse(fs.readFileSync(path.join(__dirname, '../testdata/trackers/vectors.json'), 'utf8'));
  const answer = (R, h) => ({ host: h, drop: !!(R.pixel(h) && R.pixel(h).drop), redirector: R.redirector(h) });
  const shipped = M.shippedTrackers();
  assert.ok(V.shipped.length > 20);
  for (const v of V.shipped) assert.deepEqual(answer(shipped, v.host), v, v.host);
  const synthetic = M.checkTrackers(V.synthetic.table);
  for (const v of V.synthetic.hosts) assert.deepEqual(answer(synthetic, v.host), v, v.host);
  for (const b of V.bad) assert.throws(() => M.checkTrackers(b.table), /trackers\.js/, b.why);
});
