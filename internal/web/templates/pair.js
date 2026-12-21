// pair.js: the pairing pages' one script (phone.html; docs/phone.md, "As
// built: pairing by QR").
//
// The code field shows what is typed in `pneu phone add`'s spelling,
// ABCD-EFGH, so the phone's keyboard never has to reach for the dash. The
// server reads the code with or without it (phone.NormalizeCode), so this
// only shapes the field: a page without it pairs the same.
//
// A code in the address's fragment (the QR code's URL, .../#ABCD-EFGH)
// fills the field, if it is a code in the code's own alphabet; anything
// else is ignored. Either way the fragment leaves the address
// (history.replaceState), so the code isn't kept in history. The fragment
// never reaches the server. Nothing is submitted: the user taps Pair.
//
// The handoff page and the no-session page each come as two static
// blocks: .in-browser, shown, and .in-app, `hidden` in the markup. Only in
// the Home Screen app (navigator.standalone === true) does this script
// swap them; in a browser tab, or with no script or no stylesheet, the
// in-app block stays hidden, so nothing that could finish a handoff or a
// pairing is pressable in a tab. In the app the handoff page then sends
// its form (#handoff), once; its button is there for an answer that
// never came. A session never lands in the daily browser by accident.
// That is against accident, not an attacker: anything that can run
// script here could send the form itself.
//
// format and fromHash are the pure half and run under node
// (web/pair.test.js).
(function (root) {
  'use strict';

  // format is value as the field shows it, and where caret (an index into
  // value) lands: letters and digits upper-cased, everything else dropped,
  // a dash after the fourth once there is a fifth, at most eight. The
  // caret keeps its place among the characters before it.
  function format(value, caret) {
    var keep = /[0-9A-Za-z]/;
    var chars = '';
    var before = 0;
    for (var i = 0; i < value.length; i++) {
      if (!keep.test(value[i])) continue;
      if (chars.length === 8) break;
      chars += value[i].toUpperCase();
      if (i < caret) before++;
    }
    var out = chars.length > 4 ? chars.slice(0, 4) + '-' + chars.slice(4) : chars;
    return { value: out, caret: before > 4 ? before + 1 : before };
  }

  // CODE is a code as pneu phone add makes it (phone.codeAlphabet: no 0,
  // 1, I or O), with or without its dash, in either case.
  var CODE = /^[2-9A-HJ-NP-Z]{4}-?[2-9A-HJ-NP-Z]{4}$/;

  // fromHash is the code a location.hash carries, as the field shows it,
  // or '' for anything else.
  function fromHash(hash) {
    if (typeof hash !== 'string' || hash.charAt(0) !== '#' || hash.length > 16) return '';
    var v = hash.slice(1).toUpperCase();
    if (!CODE.test(v)) return '';
    return format(v, v.length).value;
  }

  var api = { format: format, fromHash: fromHash };
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
    return;
  }

  var doc = root.document;
  var field = doc.getElementById('code');
  if (root.location.hash) {
    var code = fromHash(root.location.hash);
    try {
      root.history.replaceState(root.history.state, '', root.location.pathname + root.location.search);
    } catch (e) {}
    if (field && code) field.value = code;
  }
  if (field) {
    field.addEventListener('input', function () {
      var atEnd = field.selectionEnd === field.value.length;
      var f = format(field.value, field.selectionEnd);
      if (f.value === field.value) return;
      field.value = f.value;
      var at = atEnd ? f.value.length : f.caret;
      field.setSelectionRange(at, at);
    });
  }

  if (root.navigator.standalone !== true) return;
  doc.documentElement.setAttribute('data-app', '');
  var blocks = doc.querySelectorAll('.in-browser, .in-app');
  for (var j = 0; j < blocks.length; j++) {
    blocks[j].hidden = blocks[j].classList.contains('in-browser');
  }
  var handoff = doc.getElementById('handoff');
  if (handoff) handoff.submit();
})(this);
