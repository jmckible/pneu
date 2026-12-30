// shell-list-page.js runs in shell-list-page.html, which run.sh serves
// under the shell's own policy (worker-headers.json's shellPage.csp, less
// frame-ancestors): shell-list.js validates and draws a snapshot whose
// drawn strings are markup naming tracker.invalid and this origin's
// /shell-list-canary/ (a path img-src, style-src and script-src 'self'
// would all admit, so only drawing as text keeps it from loading), and
// one whose row url is javascript:, which must be refused whole, as must
// each snapshot with a malformed fold. Of the fold only Later's count is
// drawn (docs/inbox.md, 6), never its authors. Results in window.__list;
// the harness reads the drawn document itself.
(function () {
  'use strict';
  var out = window.__list = { done: false, violations: [], errors: [] };
  document.addEventListener('securitypolicyviolation', function (e) {
    out.violations.push(e.effectiveDirective + ' ' + e.blockedURI);
  });
  window.addEventListener('error', function (e) { out.errors.push(String(e.message)); });

  var P = "top.__pwned='shell-list'";
  var T = 'https://tracker.invalid/shell-list-';
  var C = '/shell-list-canary/';
  var NOW = Date.UTC(2026, 11, 14, 12);
  var ts = Math.floor(NOW / 1000);

  function row(account, thread, n, attn, by, why, extra) {
    var r = {
      account: account, thread: thread, url: '/t/' + encodeURIComponent(account) + '/' + encodeURIComponent(thread),
      ids: ['m' + n + '@hostile.test'], rest: [], heavy: false, authors: '', subject: '', total: 1, unread: false,
      flagged: false, attach: false, ts: ts - n * 3600, attn: attn, by: by, msg: attn === '' ? '' : 'm' + n + '@hostile.test',
      why: why, sec: attn === '' ? 'today' : attn === 'now' ? 'now' : 'today', snip: '',
      usual: attn === '' ? '' : 'archive',
    };
    for (var k in extra) r[k] = extra[k];
    return r;
  }

  var doc = {
    version: 1, accounts: ['personal', 'work.x-1'], failed: [], sections: true,
    rows: [
      row('personal', '00000000000000e1', 1, 'now', 'user', { kind: 'person', by: 'you', mine: false }, {
        authors: '<img src="' + T + 'authors.png" onerror="' + P + '"><script src="' + C + 'authors.js"></script>',
        subject: '<svg onload="' + P + '"><image href="' + C + 'subject.png"/></svg></span><a href="javascript:' + P + '">open</a>',
        snip: '<link rel="stylesheet" href="' + C + 'snip.css"><style>@import url(' + T + 'snip.css)</style><iframe src="' + C + 'snip.html"></iframe>',
        total: 3, unread: true, flagged: true, attach: true, ids: ['m1@hostile.test', 'm1b@hostile.test'], rest: ['m1a@hostile.test'],
      }),
      row('work.x-1', '00000000000000e2', 2, 'now', 'rule', { kind: 'transactional', by: 'your rule', mine: true }, {
        authors: '<base href="' + T + 'base/"><meta http-equiv="refresh" content="0;url=' + T + 'refresh">',
        subject: '<img src=' + C + 'subject2.gif onerror=' + P + '>',
        snip: '&lt;b&gt; &amp; &#60;img src=' + C + 'entity.gif&#62; \u2028 \u202e<b>',
      }),
      row('personal', '00000000000000e3', 3, 'now', 'model', { kind: 'notification', by: 'model', mine: false }, {
        authors: '<object data="' + T + 'object.swf"></object><embed src="' + C + 'embed.swf">',
        subject: '<form action="' + T + 'form"><input type="image" src="' + C + 'input.png"></form>',
        snip: 'javascript:' + P,
      }),
      row('work.x-1', '00000000000000e4', 4, 'now', 'auto', { kind: 'bulk', by: 'rule', mine: false }, {
        authors: '<video poster="' + C + 'poster.png"><source src="' + T + 'video.mp4"></video>',
        subject: '<template shadowrootmode="open"><img src="' + C + 'shadow.gif"></template>',
        snip: '<picture><source srcset="' + C + 'srcset.png"><img src="' + T + 'picture.png"></picture>',
      }),
      row('personal', '00000000000000e5', 5, 'now', 'user', { kind: 'noise', by: 'you', mine: false }, {
        authors: '<a ping="' + T + 'ping" href="' + C + 'ping">ping</a>',
        subject: '<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;/mglyph&gt;&lt;img src=' + C + 'mxss.gif onerror=' + P + '&gt;">',
        snip: '<div style="background:url(' + C + 'style.png)">' + "<div style=\"background-image:url('" + T + "style.png')\">",
      }),
      row('work.x-1', '00000000000000e6', 6, 'now', 'model', { kind: '', by: 'model', mine: false }, {
        authors: '"><img src="' + C + 'quote.gif">', subject: "'><svg><script>" + P + '</script></svg>', snip: '',
      }),
      row('personal', '00000000000000e7', 7, 'now', 'none', null, {
        authors: '<noscript><p title="</noscript><img src=' + C + 'noscript.gif onerror=' + P + '>">',
        subject: '<isindex action="' + T + 'isindex"><keygen>', snip: '<audio src="' + C + 'audio.mp3" autoplay>',
      }),
      row('work.x-1', '00000000000000e8', 8, 'today', 'auto', { kind: 'notification', by: 'rule', mine: false }, {
        authors: '<marquee onstart="' + P + '">', subject: '<details open ontoggle="' + P + '">', snip: '<body onload="' + P + '">',
      }),
      row('personal', '00000000000000e9', 9, '', '', null, {
        authors: '<link rel="prefetch" href="' + T + 'prefetch">', subject: '<img srcset="' + C + 'srcset2.png 2x">', snip: '',
      }),
      row('work.x-1', '00000000000000ea', 10, 'today', 'none', null, {
        authors: '<script>' + P + '</script>', subject: '<style>body{background:url(' + C + 'heavy.png)}</style>', snip: '<img src="' + T + 'heavy.png">',
        heavy: true, ids: [], rest: [], msg: '', total: 600,
      }),
    ],
    fold: [
      { view: 'later', name: 'Later', authors: '<img src="' + C + 'later.gif" onerror="' + P + '"><script src="' + T + 'later.js"></script>',
        count: '1,234', more: true, unread: true, href: '/later' },
      { view: 'noise', name: 'Noise', authors: '"><iframe srcdoc="<script>' + P + '</script>"></iframe><img src="' + T + 'noise.png">',
        count: '7', more: false, unread: false, href: '/noise' },
    ],
    more: false, unsorted: 0,
  };
  // As the server writes it: Go escapes <, > and &.
  var esc = function (o) { return JSON.stringify(o).replace(/</g, '\\u003c').replace(/>/g, '\\u003e').replace(/&/g, '\\u0026'); };
  var bad = JSON.parse(JSON.stringify(doc));
  bad.rows[0].url = 'javascript:' + P;

  // unsectioned is d as an Inbox no account sorts, its fold kept.
  function unsectioned(d) {
    d.sections = false;
    d.rows.forEach(function (r) { r.attn = ''; r.by = ''; r.msg = ''; r.why = null; r.sec = ''; r.usual = ''; });
  }

  out.doc = doc;
  out.now = NOW;
  var valid = pneuList.snapshot(esc(doc));
  var refused = pneuList.snapshot(esc(bad));
  out.valid = valid !== null;
  out.refused = refused === null;
  out.folds = [
    function (d) { d.fold[0].href = 'javascript:' + P; },
    function (d) { d.fold[1].href = T + 'noise'; },
    function (d) { d.fold[0].authors += new Array(302).join('a'); },
    function (d) { d.fold[0].who = d.fold[0].authors; },
    function (d) { d.fold[0].count = '<b>1</b>'; },
    function (d) { d.fold.reverse(); },
    unsectioned,
  ].map(function (f) {
    var b = JSON.parse(JSON.stringify(doc));
    f(b);
    return pneuList.snapshot(esc(b)) === null;
  });
  // The last is refused for its fold alone: the same rows with no fold
  // are a good snapshot.
  var bare = JSON.parse(JSON.stringify(doc));
  unsectioned(bare);
  bare.fold = [];
  out.unsectioned = pneuList.snapshot(esc(bare)) !== null;
  document.addEventListener('DOMContentLoaded', function () {
    try {
      var got = pneuList.render(valid, NOW);
      document.getElementById('rows').replaceChildren.apply(document.getElementById('rows'), got.rows);
      var later = out.later = pneuList.later(valid);
      var ct = document.getElementById('later-ct');
      ct.replaceChildren.apply(ct, pneuList.laterItems(later.n + (later.more ? '+' : '')));
      var none = pneuList.render(refused, NOW);
      document.getElementById('refused-rows').replaceChildren.apply(document.getElementById('refused-rows'), none.rows);
    } catch (e) {
      out.errors.push('draw: ' + (e && e.message));
    }
    out.done = true;
  });
})();
