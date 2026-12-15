// dialog.js — what the two confirming dialogs share, the unsubscribe
// confirmation (actions.js) and the attention chooser (attn.js), so each
// exists once: how a sender's string is drawn (segments, field), and the
// arming and the keys of a control that confirms (docs/actions.md). The
// desk's and the phone's pages load it, and the local inbox's shell,
// which loads attn.js without actions.js. el and field need a document;
// the rest also runs under node --test (web/actions.test.js).
//
// The sender is the adversary: a sender's string reaches the document only
// through textContent, in a <bdi> of its own, its format and bidi controls
// drawn visibly.
(function (root) {
  'use strict';

  var CF = /[\p{Cf}\p{Cs}\u2028\u2029]/u;

  // shown reports whether code point ch is drawn as an escape: format and
  // bidi controls, lone surrogates, line/paragraph separators, and C0/C1
  // controls (a multiline field keeps its newlines and tabs).
  function shown(ch, multiline) {
    var c = ch.codePointAt(0);
    if (c < 0x20 || (c >= 0x7f && c <= 0x9f)) return !(multiline && (c === 0x0a || c === 0x09));
    return CF.test(ch);
  }

  function escapeCp(ch) {
    var h = ch.codePointAt(0).toString(16).toUpperCase();
    while (h.length < 4) h = '0' + h;
    return '\\u{' + h + '}';
  }

  // segments splits s into plain runs {t} and escaped controls {c}.
  function segments(s, multiline) {
    var out = [], run = '';
    for (var ch of String(s == null ? '' : s)) {
      if (shown(ch, multiline)) {
        if (run) { out.push({ t: run }); run = ''; }
        out.push({ c: escapeCp(ch) });
      } else {
        run += ch;
      }
    }
    if (run) out.push({ t: run });
    return out;
  }

  // visible is segments as one string, as the page draws it.
  function visible(s, multiline) {
    return segments(s, multiline).map(function (g) { return g.t != null ? g.t : g.c; }).join('');
  }

  // cap cuts s to n code points (before escaping), marking a cut with '…'.
  function cap(s, n) {
    var a = Array.from(String(s == null ? '' : s));
    if (a.length <= n) return { text: a.join(''), cut: false };
    return { text: a.slice(0, n).join('') + '…', cut: true };
  }

  // Arming: a confirming control acts only once its dialog has rendered and
  // the key that brought it up has been released. Until then every key and
  // click is dropped; repeats always are. init is that key's event ({code,
  // key}), or null when a click brought it up.
  function Arming(init) {
    this.code = (init && init.code) || '';
    this.key = (init && init.key) || '';
    this.released = !init;
    this.drawn = false;
  }
  Arming.prototype.rendered = function () { this.drawn = true; };
  Arming.prototype.keyup = function (e) {
    if (this.released || !e) return;
    if (this.code ? e.code === this.code : String(e.key).toLowerCase() === this.key.toLowerCase()) this.released = true;
  };
  Arming.prototype.armed = function () { return this.drawn && this.released; };
  Arming.prototype.accept = function (e) { return !(e && e.repeat) && this.armed(); };

  // Keys that inspect the armed dialog natively: Tab moves between the
  // disclosure and the scrollable fields; the rest scroll the focused one.
  var SCROLL = { ArrowUp: 1, ArrowDown: 1, ArrowLeft: 1, ArrowRight: 1, PageUp: 1, PageDown: 1, Home: 1, End: 1, ' ': 1 };

  // dialogKey decides a keydown inside the dialog (which never lets one
  // reach the app's map). armed: the dialog's arming (Arming.armed());
  // keys: the phase's key map; target: 'button', 'summary' or 'other', what
  // has focus. Returns
  //   'act'    run keys[e.key]
  //   'press'  Enter/Space on a focused button: run that button's action
  //   'native' leave the browser's default (focus, toggle, scroll)
  //   'drop'   nothing
  // Nothing but 'drop' before arming; acting never on a repeat.
  function dialogKey(e, armed, keys, target) {
    if (!armed || e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return 'drop';
    var k = e.key;
    if (keys && Object.prototype.hasOwnProperty.call(keys, k) && typeof keys[k] === 'function') return e.repeat ? 'drop' : 'act';
    if (k === 'Tab') return 'native'; // from any focus, a button's included
    var press = k === 'Enter' || k === ' ';
    if (target === 'button') return press && !e.repeat ? 'press' : 'drop';
    if (target === 'summary' && press) return e.repeat ? 'drop' : 'native';
    if (SCROLL[k] === 1) return 'native';
    return 'drop';
  }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // field is one untrusted string: its own isolated <bdi>, controls drawn as
  // escapes. n caps a label; whole (a limit) refuses rather than cuts.
  function field(s, opts) {
    opts = opts || {};
    var b = el('bdi', 'untrusted' + (opts.cls ? ' ' + opts.cls : ''));
    var text = String(s == null ? '' : s);
    if (opts.cap) text = cap(text, opts.cap).text;
    segments(text, opts.multiline).forEach(function (g) {
      if (g.t != null) b.appendChild(document.createTextNode(g.t));
      else b.appendChild(el('span', 'ctl', g.c));
    });
    return b;
  }

  var D = { segments: segments, visible: visible, cap: cap, Arming: Arming, dialogKey: dialogKey, el: el, field: field };
  if (typeof module === 'object' && module.exports) {
    module.exports = D;
    return;
  }
  var Pneu = (root.Pneu = root.Pneu || {});
  Pneu.dialog = D;
})(typeof window !== 'undefined' ? window : this);
