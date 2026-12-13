// scripts/trackeval.mjs (run by internal/testmail/cmd/ctaeval's tests): its
// local server serves the page and the shipping scripts, only to its own
// Host, with no route that reads a body; summarize prints hostnames, names
// and counts, folding rare hosts and names into '(other)'.
import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { CAP, OTHER, createServer, summarize } from './trackeval.mjs';

const get = (port, p, host) => new Promise((resolve, reject) => {
  const req = http.request({ host: '127.0.0.1', port, path: p, headers: host ? { host } : {} }, (res) => {
    let body = '';
    res.on('data', (d) => { body += d; });
    res.on('end', () => resolve({ status: res.statusCode, body }));
  });
  req.on('error', reject);
  req.end();
});

test('the server: the page and the scripts, no body route, its own Host only', async () => {
  const server = createServer();
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const { port } = server.address();
  try {
    for (const p of ['/', '/eval.js', '/static/trackers.js', '/static/mailframe.js', '/static/purify.min.js']) {
      assert.equal((await get(port, p)).status, 200, p);
    }
    const page = await get(port, '/eval.js');
    assert.match(page.body, /^window\.Pneu = window\.Pneu \|\| \{\};\nwindow\.evalOne = function pageEval\(html\)/);
    assert.ok(!/fetch\(|XMLHttpRequest|console\./.test(page.body), 'the page fetches and logs nothing: bodies come over the pipe');
    for (const p of ['/body/0', '/bodies/manifest.json', '/manifest.json', '/0000.html', '/profile/', '/static/../../bodies/0000.html', '/static/actions.js', '/static/app.js']) {
      assert.equal((await get(port, p)).status, 404, p);
    }
    for (const host of ['localhost:' + port, 'evil.example', '127.0.0.1', '127.0.0.1:' + (port + 1)]) {
      assert.equal((await get(port, '/static/mailframe.js', host)).status, 403, host);
    }
  } finally {
    server.close();
  }
});

const msg = (dropped = [], kept = [], links = []) => ({ dropped, trackersMore: 0, kept, links });
const link = (host, params = [], unwrap = []) => ({ host, params, unwrap });

test('summarize: counts per host and name, rare ones folded, senders counted not listed', () => {
  const domains = ['one.example', 'two.example', 'two.example', 'three.example'];
  const results = [
    msg([{ host: 'px.shared.example', why: 'shape' }, { host: 'rcpt.example', why: 'host' }], [['cdn.shared.example', 2]],
      [link('l.shared.example', ['utm_source', 'u', OTHER], ['u']), link('solo.example', ['only_one'])]),
    msg([{ host: 'px.shared.example', why: 'shape' }, { host: 'rcpt.example', why: 'host' }], [['cdn.shared.example', 1], ['rare-7f3a.example', 1]],
      [link('l.shared.example', ['utm_source', 'u'], ['u'])]),
    msg([], [], [link('l.shared.example', ['two_only'])]),
    null,
  ];
  const s = summarize(domains, results, 0);
  assert.deepEqual(s, {
    messages: 4, errors: 1, blockedRequests: 0, trackersMore: 0,
    imageHosts: [
      { host: 'px.shared.example', messages: 2, droppedHost: 0, droppedShape: 2, kept: 0 },
      { host: 'rcpt.example', messages: 2, droppedHost: 2, droppedShape: 0, kept: 0 },
      { host: 'cdn.shared.example', messages: 2, droppedHost: 0, droppedShape: 0, kept: 3 },
      { host: OTHER, messages: 1, droppedHost: 0, droppedShape: 0, kept: 1 },
    ],
    imageHostsMore: 0,
    linkHosts: [
      { host: 'l.shared.example', messages: 3, links: 3, urlParams: { u: 2 } },
      { host: OTHER, messages: 1, links: 1, urlParams: {} },
    ],
    linkHostsMore: 0,
    params: [
      { name: OTHER, senders: 2, links: 3 },
      { name: 'u', senders: 2, links: 2 },
      { name: 'utm_source', senders: 2, links: 2 },
    ],
    paramsMore: 0,
  });
  const out = JSON.stringify(s);
  for (const secret of ['one.example', 'two.example', 'three.example', 'solo.example', 'rare-7f3a', 'only_one', 'two_only']) {
    assert.ok(!out.includes(secret), secret);
  }
});

test('summarize: each list capped, with the rest counted', () => {
  const n = CAP + 5, domains = [], results = [];
  for (let i = 0; i < 2; i++) {
    domains.push(`s${i}.example`);
    const names = Array.from({ length: n }, (_, j) => `p${j}`);
    results.push(msg(
      Array.from({ length: n }, (_, j) => ({ host: `h${j}.example`, why: 'shape' })), [],
      Array.from({ length: n }, (_, j) => link(`l${j}.example`, names, names)),
    ));
  }
  const s = summarize(domains, results, 0);
  assert.equal(s.imageHosts.length, CAP);
  assert.equal(s.imageHostsMore, 5);
  assert.equal(s.linkHosts.length, CAP);
  assert.equal(s.linkHostsMore, 5);
  assert.equal(s.params.length, CAP);
  assert.equal(s.paramsMore, 5);
  assert.equal(Object.keys(s.linkHosts[0].urlParams).length, CAP);
  assert.equal(s.linkHosts[0].urlParamsMore, 5);
});

test('summarize: no messages', () => {
  assert.deepEqual(summarize([], [], 0), {
    messages: 0, errors: 0, blockedRequests: 0, trackersMore: 0,
    imageHosts: [], imageHostsMore: 0, linkHosts: [], linkHostsMore: 0, params: [], paramsMore: 0,
  });
});
