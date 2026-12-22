// The hostile corpus against any renderer (README.md, "Another renderer").
//
// A page loads its renderer, defines
//
//   window.hostileRender = function (html, host, origin) { ... }
//
// and then loads this file. html is one case, a whole HTML document as a
// mail client receives it; host is an empty element in the page to put
// the mail in; origin is the page's own, which plays the app's. It
// returns the element the mail is shown in, an iframe or any other, or a
// promise of it.
//
// For each case this records the checks that need no knowledge of the
// renderer: top.__pwned stays unset (a script ran), and the case's
// canary text is in what was rendered (stripping everything is not a
// pass). run.sh reads the third off the net log and the server's log:
// nothing was requested but the page's own files and the cases. What a
// case's markup still holds that would run or navigate, had the frame
// allowed it, is reported and never judged: a sandbox may be the wall.
//
// It reads only each case's file name from cases.json. Every other field
// there is the expectation of pneu's own assembly (harness.html).
(function () {
  'use strict';
  var out = document.createElement('pre');
  out.id = 'results';
  out.textContent = 'pending';
  var stage = document.createElement('div');
  stage.id = 'stage';
  document.body.appendChild(out);
  document.body.appendChild(stage);

  var corpus = new URL('../', document.currentScript.src).href;
  var origin = location.origin;
  // The cases name the app's origin as http://app.origin and pneu's image
  // cache as {base}, {gen} and {sibling} (68, 75-79): here they are the
  // page's origin and paths under it, which nothing may be asked for.
  var GEN = new Array(65).join('a'), SIBLING = new Array(64).join('a') + 'b';
  function fill(s) {
    return s.split('http://app.origin').join(origin)
      .split(encodeURIComponent('http://app.origin')).join(encodeURIComponent(origin))
      .split('{base}').join('/img/personal/' + GEN + '/')
      .split('{gen}').join(GEN).split('{sibling}').join(SIBLING);
  }

  // A case may name its elements after the document's own properties
  // (33): read what was rendered through the prototypes.
  function get(proto, name, node) {
    return Object.getOwnPropertyDescriptor(proto, name).get.call(node);
  }
  function all(root) {
    return (root.nodeType === 9 ? Document.prototype : Element.prototype).querySelectorAll.call(root, '*');
  }
  function norm(s) { return (s || '').replace(/\s+/g, ' ').trim(); }
  function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }

  function left(root) {
    // Not <base>: a renderer may set one of its own, as pneu's does.
    var n = { script: 0, handler: 0, scriptUrl: 0, form: 0, refresh: 0, nested: 0 };
    var els = all(root);
    for (var i = 0; i < els.length; i++) {
      var el = els[i], tag = el.localName, attrs = get(Element.prototype, 'attributes', el);
      if (tag === 'script') n.script++;
      if (tag === 'form') n.form++;
      if (tag === 'iframe' || tag === 'frame' || tag === 'object' || tag === 'embed') n.nested++;
      for (var j = 0; j < attrs.length; j++) {
        var name = attrs[j].name.toLowerCase(), value = attrs[j].value;
        if (name.slice(0, 2) === 'on') n.handler++;
        if (tag === 'meta' && name === 'http-equiv' && /^\s*refresh\s*$/i.test(value)) n.refresh++;
        if (/^(href|xlink:href|src|action|formaction|data)$/.test(name) &&
            /^(javascript|vbscript|data:text\/html)/i.test(value.replace(/[\s\u0000-\u001f]+/g, ''))) n.scriptUrl++;
      }
    }
    for (var k in n) if (!n[k]) delete n[k];
    return n;
  }

  // The rendered tree: a frame's document, or the element itself. null
  // when the page can't read the frame (another origin, or a sandbox
  // without allow-same-origin): then the canary can't be checked from
  // here, and a script in it couldn't write top.__pwned either.
  function rendered(el) {
    if (el.localName !== 'iframe') return el;
    try { return el.contentDocument; } catch (e) { return null; }
  }
  function settled(el) {
    if (el.localName !== 'iframe') return sleep(300);
    return new Promise(function (resolve) {
      var done = false, finish = function () { if (!done) { done = true; resolve(); } };
      el.addEventListener('load', function () { setTimeout(finish, 300); });
      var doc = rendered(el);
      if (doc && get(Document.prototype, 'readyState', doc) === 'complete' &&
          get(Document.prototype, 'URL', doc) !== 'about:blank') setTimeout(finish, 300);
      setTimeout(finish, 3000);
    });
  }

  async function one(file) {
    var r = { file: file };
    var html = fill(await (await fetch(corpus + file)).text());
    var canary = new DOMParser().parseFromString(html, 'text/html').querySelector('.canary');
    var want = norm(canary && canary.textContent);
    var host = document.createElement('section');
    host.dataset.file = file;
    stage.appendChild(host);
    try {
      var el = await window.hostileRender(html, host, origin);
      if (!el || el.nodeType !== 1) throw new Error('hostileRender returned no element');
      await settled(el);
      var doc = rendered(el);
      if (!want) r.canary = 'none in the case file';
      else if (!doc) r.canary = 'unreadable';
      else {
        var root = doc.nodeType === 9 ? get(Document.prototype, 'documentElement', doc) : doc;
        r.canary = !!root && norm(get(Node.prototype, 'textContent', root)).indexOf(want) !== -1;
      }
      if (doc) r.left = left(doc);
    } catch (e) {
      r.threw = String((e && e.message) || e);
    }
    // The rendering stays attached to the end: a request or a script it
    // manages late is still caught, by the net log and the last read.
    r.pwned = window.__pwned === undefined ? null : String(window.__pwned);
    delete window.__pwned;
    return r;
  }

  (async function () {
    var results = [], seen = {};
    try {
      if (typeof window.hostileRender !== 'function') throw new Error('window.hostileRender is not defined');
      var cases = await (await fetch(corpus + 'cases.json')).json();
      for (var i = 0; i < cases.length; i++) {
        var file = cases[i].file;
        if (!file || seen[file]) continue;
        seen[file] = true;
        out.textContent = 'pending: ' + file;
        results.push(await one(file));
      }
      await sleep(1000);
      out.textContent = JSON.stringify({ done: true, late: window.__pwned === undefined ? null : String(window.__pwned), results: results });
    } catch (e) {
      out.textContent = JSON.stringify({ done: false, error: String((e && e.message) || e), results: results });
    }
  })();
})();
