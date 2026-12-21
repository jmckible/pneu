// pair.js: the pairing form's code field (phone.html). It shows what is
// typed in `pneu phone add`'s spelling, ABCD-EFGH, so the phone's
// keyboard never has to reach for the dash. The server reads the code with
// or without it (phone.NormalizeCode), so this only shapes the field: a
// page without it pairs the same.
//
// format is the pure half and runs under node (web/pair.test.js).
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

  var api = { format: format };
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
    return;
  }

  var field = root.document.getElementById('code');
  if (!field) return;
  field.addEventListener('input', function () {
    var atEnd = field.selectionEnd === field.value.length;
    var f = format(field.value, field.selectionEnd);
    if (f.value === field.value) return;
    field.value = f.value;
    var at = atEnd ? f.value.length : f.caret;
    field.setSelectionRange(at, at);
  });
})(this);
