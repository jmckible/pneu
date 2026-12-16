// compose.js — the browser half of reply and compose (internal/web/compose.go
// is the contract): the HTML-only quote, address autocomplete, Cc/Bcc
// reveal, localStorage drafts, attachments and images in the text,
// Ctrl+Enter.
//
// The top half is pure (no DOM, no fetch) and runs under node --test
// (web/compose.test.js). The bottom half wires it to main.compose and only
// runs in a browser. Every string it puts into the page goes through
// textContent, .value or, in the body, execCommand (edit).
(function (root) {
  'use strict';

  // ---- html → text ---------------------------------------------------------
  // htmlToText walks anything shaped like a DOM node — {nodeType, nodeName,
  // childNodes, getAttribute, textContent} — so the tests can hand-build one.

  var SKIP = /^(HEAD|STYLE|SCRIPT|TITLE|META|LINK|TEMPLATE|NOSCRIPT|SVG|MATH|IFRAME|OBJECT|SELECT|DATALIST)$/;
  // Blocks separated by a blank line; everything in BLOCK1 by a line break.
  var BLOCK2 = /^(P|H[1-6]|UL|OL|DL|PRE|TABLE|FIGURE|HR|ADDRESS|FIELDSET)$/;
  var BLOCK1 = /^(DIV|SECTION|ARTICLE|HEADER|FOOTER|MAIN|NAV|ASIDE|CENTER|TR|TBODY|THEAD|TFOOT|CAPTION|DT|DD|FIGCAPTION|DETAILS|SUMMARY|FORM|BODY|HTML|LI)$/;
  var INVISIBLE = /[­͏​-‍⁠﻿]/g; // soft hyphen, zero-width padding in marketing preheaders

  function name(n) { return String(n.nodeName || '').toUpperCase(); }
  function attr(n, a) { return typeof n.getAttribute === 'function' ? n.getAttribute(a) : null; }

  function Out() { this.s = ''; this.marker = -1; }
  // block ensures the output ends in at least n newlines (none at the start,
  // none right after a list marker).
  Out.prototype.block = function (n) {
    if (!this.s || this.s.length === this.marker) return;
    var have = /\n*$/.exec(this.s)[0].length;
    while (have < n) { this.s += '\n'; have++; }
  };
  Out.prototype.br = function () { this.s += '\n'; };
  Out.prototype.text = function (t, pre) {
    t = String(t).replace(INVISIBLE, '');
    if (pre) { this.s += t.replace(/\r\n?/g, '\n'); return; }
    t = t.replace(/\s+/g, ' ');
    var s = this.s;
    if (!s || s.charAt(s.length - 1) === '\n' || s.charAt(s.length - 1) === ' ') t = t.replace(/^ /, '');
    this.s += t;
  };
  Out.prototype.raw = function (t) { this.s += t; };

  function walk(node, out, st) {
    if (node.nodeType === 3) { out.text(node.textContent == null ? node.nodeValue : node.textContent, st.pre); return; }
    if (node.nodeType !== 1 && node.nodeType !== 9 && node.nodeType !== 11) return;
    var nm = name(node);
    if (SKIP.test(nm)) return;
    // Hidden preheaders ("View in browser" teasers) aren't part of what was read.
    if (/display\s*:\s*none/i.test(attr(node, 'style') || '') || attr(node, 'hidden') != null) return;
    var kids = node.childNodes || [];
    var each = function (o, s) { for (var i = 0; i < kids.length; i++) walk(kids[i], o, s); };

    if (nm === 'BR') { out.br(); return; }
    if (nm === 'HR') { out.block(2); out.raw('---'); out.block(2); return; }
    if (nm === 'IMG') { var alt = attr(node, 'alt'); if (alt && alt.trim()) out.text(alt); return; }
    if (nm === 'BLOCKQUOTE') {
      var inner = new Out();
      each(inner, { pre: st.pre, depth: 0 });
      var q = finish(inner.s);
      if (!q) return;
      out.block(2);
      out.raw(quoteLines(q));
      out.block(2);
      return;
    }
    if (nm === 'LI') {
      out.block(1);
      out.raw(new Array(Math.max(0, st.depth - 1) + 1).join('  ') + '- ');
      out.marker = out.s.length;
      each(out, st);
      out.block(1);
      return;
    }
    if (nm === 'A') {
      var href = (attr(node, 'href') || '').trim();
      var start = out.s.length;
      each(out, st);
      var text = out.s.slice(start).trim();
      var bare = href.replace(/^mailto:/i, '');
      // An image link with no alt text adds nothing but a tracking URL; a
      // tel: link's text is the number (noted, it breaks Gmail's quote fold).
      if (text && href && href.charAt(0) !== '#' && !/^tel:/i.test(href) && text !== href && text !== bare) out.text(' <' + href + '>');
      return;
    }
    if (nm === 'TD' || nm === 'TH') { each(out, st); out.text(' '); return; }

    var b = BLOCK2.test(nm) ? 2 : BLOCK1.test(nm) ? 1 : 0;
    if ((nm === 'UL' || nm === 'OL') && st.depth > 0) b = 1; // nested list: no blank line
    if (b) out.block(b);
    var sub = st;
    if (nm === 'PRE') sub = { pre: true, depth: st.depth };
    else if (nm === 'UL' || nm === 'OL') sub = { pre: st.pre, depth: st.depth + 1 };
    each(out, sub);
    if (b) out.block(b);
  }

  // finish trims line ends, collapses blank runs to one, trims the ends.
  function finish(s) {
    var lines = s.split('\n').map(function (l) { return l.replace(/[ \t]+$/, ''); });
    var out = [];
    lines.forEach(function (l) {
      if (l === '' && (out.length === 0 || out[out.length - 1] === '')) return;
      out.push(l);
    });
    while (out.length && out[out.length - 1] === '') out.pop();
    return out.join('\n');
  }

  function htmlToText(node) {
    if (!node) return '';
    var out = new Out();
    walk(node, out, { pre: false, depth: 0 });
    return finish(out.s);
  }

  // quoteLines prefixes each line with "> " (">" for a blank one), as the
  // server's quoteText does. No trailing newline.
  function quoteLines(text) {
    return String(text).split('\n').map(function (l) { return l ? '> ' + l : '>'; }).join('\n');
  }

  // quote is the block appended after the attribution: one line each,
  // newline-terminated like the server's plain-text quote.
  function quote(text) {
    text = finish(String(text).replace(/\r\n?/g, '\n'));
    return text ? quoteLines(text) + '\n' : '';
  }

  // ---- recipient tokens -----------------------------------------------------

  // tokenAt finds the comma/semicolon-separated recipient around caret,
  // ignoring separators inside a quoted display name. start is past the
  // leading whitespace; query is what's typed from there to the caret.
  function tokenAt(value, caret) {
    value = String(value);
    caret = Math.max(0, Math.min(value.length, caret == null ? value.length : caret));
    var start = 0, end = value.length, inQ = false;
    for (var i = 0; i < value.length; i++) {
      var c = value.charAt(i);
      if (c === '\\' && inQ) { i++; continue; }
      if (c === '"') inQ = !inQ;
      else if (!inQ && (c === ',' || c === ';')) {
        if (i < caret) start = i + 1;
        else { end = i; break; }
      }
    }
    while (start < end && /\s/.test(value.charAt(start))) start++;
    var q = start <= caret ? value.slice(start, caret) : '';
    return { start: start, end: end, query: q.trim() };
  }

  // replaceToken swaps the token for the chosen address and a ", " so the
  // next one can be typed; returns the new value and caret.
  function replaceToken(value, tok, choice) {
    value = String(value);
    var before = value.slice(0, tok.start);
    if (before && !/\s$/.test(before)) before += ' ';
    var rest = value.slice(tok.end).replace(/^\s*[,;]?\s*/, '');
    var head = before + choice + ', ';
    return { value: head + rest, caret: head.length };
  }

  // ---- drafts ---------------------------------------------------------------

  var DRAFT_PREFIX = 'pneu:draft:';
  var DRAFT_CAP = 20;
  var FIELDS = ['to', 'cc', 'bcc', 'subject', 'body'];

  // A draft is {fields…, account, files, at, id, idAt, sent}. account is the
  // From picked, '' on a reply, whose account is fixed, and absent from an
  // older draft; alone it makes no draft (sameFields). id is its draft id, the
  // form's message_id: the server's send log (compose.go, SendLog) answers
  // a repeat of it from its record instead of sending again, so it lives
  // with the draft and a reopened draft is the same send. sent is that it
  // has been submitted; idAt, when it first was, or until then when it was
  // minted. Never a later submit, which may not have reached the server: its
  // record would be older than the draft says.
  var ID_RE = /^<[0-9a-f]{32}@pneu\.[A-Za-z0-9.-]{1,253}>$/; // compose.go generatedIDRE
  // The server keeps a send's record 30 days (web.SendKeep); past that an
  // id guarantees nothing: a draft never submitted gets a new one (draftID),
  // and a submitted one doesn't go (sentBlock).
  var DAY = 24 * 60 * 60 * 1000;
  var ID_KEEP = 30 * DAY;

  // parseDraft reads a stored draft, or null when it isn't one.
  function parseDraft(json) {
    var v;
    try { v = JSON.parse(json); } catch (e) { return null; }
    if (!v || typeof v !== 'object') return null;
    for (var i = 0; i < FIELDS.length; i++) if (typeof v[FIELDS[i]] !== 'string') return null;
    if (typeof v.at !== 'number') v.at = 0;
    if (typeof v.id !== 'string' || !ID_RE.test(v.id) || typeof v.idAt !== 'number') { delete v.id; delete v.idAt; }
    v.sent = v.sent === true;
    if (typeof v.account !== 'string') delete v.account;
    v.files = parseFiles(v.files);
    return v;
  }

  // draftID is the stored draft's id, or null when the page's fresh id
  // should stand. A submitted draft keeps its id whatever the clock says:
  // an unresolved send is abandoned only by an explicit discard, and past the
  // server's record it isn't sent at all (sentBlock). A draft never submitted
  // drops an id older than that record would be.
  function draftID(d, now) {
    if (!d || !d.id) return null;
    if (d.sent) return d.id;
    var age = now - d.idAt;
    return age >= 0 && age < ID_KEEP ? d.id : null;
  }

  // sentBlock is why a draft can't be submitted again, or '': the server's
  // record of it may be gone, and then it would go out a second time. A day
  // less than the record is kept, since neither the two clocks nor the prune
  // is exact; a time in the future says nothing of its age.
  function sentBlock(sent, idAt, now) {
    var age = now - idAt;
    if (!sent || age >= 0 && age < ID_KEEP - DAY) return '';
    return 'Not sent again: this draft was sent, or may have been, too long ago for pneu to check. Look in Sent in Gmail; to send it anyway, copy the text, discard the draft and start again.';
  }

  // takeDraft is what a page does with the stored draft d (or null), as it
  // loads and again when it comes back from the back-forward cache, where
  // its own fields may be older than what another page stored since. page:
  // {now, id, idAt: the form's own, marker: settle's id, markerAt: its idAt,
  // error: a failed send's re-render as it loads, had: this page's draft was
  // in storage}.
  // Returns {leave: the draft was sent or discarded elsewhere, draft: what
  // to put on the page or null, id, idAt, sent}.
  function takeDraft(d, page) {
    var t = { leave: false, draft: d, id: page.id, idAt: page.idAt, sent: !!d && d.sent };
    if (page.error) {
      // The server re-rendered what was sent, under the id it was sent
      // with: that is the draft now.
      t.draft = null;
      if (d && d.id === page.id) t.idAt = d.idAt;
      return t;
    }
    var id = draftID(d, page.now);
    if (id) { t.id = id; t.idAt = d.idAt; }
    else if (page.marker) { t.id = page.marker; t.idAt = page.markerAt; t.sent = true; } // the draft lost it; the marker kept it
    else if (!d && page.had) t.leave = true;
    return t;
  }

  // takeFiles is the files a page back from the cache has with the stored
  // draft d: d's, and the page's own images out of the text while d is still
  // the page's draft with the page's text, since Chromium's undo can have
  // their markers back. In a text another page has changed, the same marker
  // may be only something typed there. page: {id, body, files}.
  function takeFiles(d, page) {
    var taken = liveFiles(d.body, d.files);
    if (d.id !== page.id || d.body !== page.body) return taken;
    var placed = liveFiles(page.body, page.files);
    return taken.concat(page.files.filter(function (f) { return placed.indexOf(f) < 0; }));
  }

  // pickAccount is the draft's account when From offers it, or ''. options
  // is the select's, or null when the account is fixed.
  function pickAccount(account, options) {
    return account && Array.prototype.some.call(options || [], function (o) { return o.value === account && !o.disabled; }) ? account : '';
  }

  // saveDraft stores draft under key and reads it back: false when the
  // browser didn't keep it.
  function saveDraft(local, key, draft) {
    var json = JSON.stringify(draft);
    try { capDrafts(local, key); } catch (e) { /* the store below decides */ }
    try {
      local.setItem(key, json);
      return local.getItem(key) === json;
    } catch (e) { return false; }
  }

  // noteSave follows how the files (filesJSON) are stored, through each save:
  // note is {stored: as the browser last kept them, seen: as the last save
  // had them}. True when the page must say that they aren't: a change to
  // them wasn't kept, and no save has said so since it was made.
  function noteSave(note, files, kept) {
    var warn = !kept && files !== note.stored && files !== note.seen;
    note.seen = files;
    if (kept) note.stored = files;
    return warn;
  }

  // persistForSend stores draft (with its id) in local, reads it back, and
  // only then leaves the marker, with a second copy of id and idAt, in session.
  // False when local storage didn't keep the id: the send must not go,
  // or a reopened draft would send again under a new id.
  function persistForSend(local, session, key, draft) {
    try {
      local.setItem(key, JSON.stringify(draft));
      var back = parseDraft(local.getItem(key));
      if (!back || back.id !== draft.id || !back.sent) return false;
    } catch (e) { return false; }
    try { session.setItem(SENDING_KEY, JSON.stringify({ key: key, id: draft.id, at: draft.idAt })); } catch (e) { /* the second copy only */ }
    return true;
  }

  // capDrafts trims the stored drafts to DRAFT_CAP, oldest first, never
  // touching the active draft (key) or a submitted one: its id is what
  // keeps a resend from being a second send.
  function capDrafts(s, key) {
    var entries = [];
    for (var i = 0; i < s.length; i++) {
      var k = s.key(i);
      if (!k || k.indexOf(DRAFT_PREFIX) !== 0 || k === key) continue;
      var d = parseDraft(s.getItem(k));
      if (d && d.sent) continue;
      entries.push({ key: k, at: d ? d.at : 0 });
    }
    prune(entries, DRAFT_CAP - 1).forEach(function (k) { s.removeItem(k); });
  }

  // submitDraft is the submit handler's storage work: trim first, then
  // persist and read back, so nothing runs after the check that could
  // undo it. False: don't send.
  function submitDraft(local, session, key, draft) {
    try { capDrafts(local, key); } catch (e) { /* the persist below decides */ }
    return persistForSend(local, session, key, draft);
  }

  function sameFields(a, b) {
    return FIELDS.every(function (f) { return (a[f] || '') === (b[f] || ''); }) && filesJSON(a.files) === filesJSON(b.files);
  }

  // prune takes [{key, at}] and returns the keys to delete so that at most
  // cap remain, newest by at kept.
  function prune(entries, cap) {
    cap = cap == null ? DRAFT_CAP : cap;
    var sorted = entries.slice().sort(function (a, b) { return (b.at || 0) - (a.at || 0); });
    return sorted.slice(cap).map(function (e) { return e.key; });
  }

  // ---- files ----------------------------------------------------------------
  // A draft's files, its manifest (docs/compose-files.md): [{id, name, type,
  // size, inline}], id the sha256 the server's outbox holds the bytes by. An
  // entry with no id is an upload that never finished.

  var FILE_ID_RE = /^[0-9a-f]{64}$/;
  // outbox.go's maxFilesBytes and maxFiles; the rendered message's own
  // length is the rule, which the server has.
  var MAX_FILES_BYTES = 18000000;
  var MAX_FILES = 100;
  var RASTER = /^image\/(png|jpeg|gif|webp)$/;

  // parseFiles reads a manifest, as JSON or the array itself. An entry that
  // isn't whole stays, without its id: it blocks the send, where dropping it
  // would let the message go without a file its writer thinks is on it. It
  // stays as an attached one, since an inline one shows only where the text
  // has its name. For the same reason a manifest that isn't one is a single
  // such entry.
  function parseFiles(v) {
    if (v == null || v === '') return [];
    if (typeof v === 'string') { try { v = JSON.parse(v); } catch (e) { v = null; } }
    if (!Array.isArray(v)) v = [null];
    return v.map(function (e) {
      e = e && typeof e === 'object' ? e : {};
      var whole = typeof e.name === 'string' && typeof e.type === 'string' && typeof e.size === 'number' && e.size >= 0 &&
        typeof e.inline === 'boolean' && (!e.inline || RASTER.test(e.type)); // the server takes no other inline
      var f = {
        name: typeof e.name === 'string' ? e.name : 'file',
        type: typeof e.type === 'string' ? e.type : '',
        size: typeof e.size === 'number' && e.size >= 0 ? e.size : 0,
        inline: whole && e.inline,
      };
      if (whole && typeof e.id === 'string' && FILE_ID_RE.test(e.id)) f.id = e.id;
      return f;
    });
  }

  // filesJSON is the manifest as the form posts it: '' for none, and the
  // same string for the same files.
  function filesJSON(files) {
    var list = parseFiles(files || []);
    if (!list.length) return '';
    return JSON.stringify(list.map(function (f) {
      var e = { name: f.name, type: f.type, size: f.size, inline: f.inline };
      if (f.id) e.id = f.id;
      return e;
    }));
  }

  function filesSize(files) {
    return files.reduce(function (n, f) { return n + f.size; }, 0);
  }

  // sizeText is decimal, as the limit is.
  function sizeText(n) {
    if (n < 1000) return n + ' B';
    if (n < 999500) return (n / 1000).toFixed(n < 10000 ? 1 : 0) + ' KB';
    return (n / 1e6).toFixed(1) + ' MB';
  }

  // refuseFile is why a picked file can't join files, or ''.
  function refuseFile(files, file) {
    if (files.length >= MAX_FILES) return 'Not attached: ' + MAX_FILES + ' files is the most a message can have.';
    if (filesSize(files) + file.size > MAX_FILES_BYTES) {
      return 'Not attached: “' + file.name + '” (' + sizeText(file.size) + ') would take this message’s files past ' + sizeText(MAX_FILES_BYTES) + '.';
    }
    return '';
  }

  // sendBlock is why the message can't go yet, or ''. A file's state, beside
  // its manifest entry: 'up' while it uploads, 'failed', 'gone' once the
  // server says it doesn't have it. A draft already submitted (sent) goes
  // with one gone: Gmail may have it, and only the server's record can say.
  function sendBlock(files, sent) {
    // An undo that has an image back can pass either limit.
    if (files.length > MAX_FILES) return 'Not sent: ' + MAX_FILES + ' files is the most a message can have.';
    if (filesSize(files) > MAX_FILES_BYTES) return 'Not sent: this message’s files come to more than ' + sizeText(MAX_FILES_BYTES) + '. Remove one.';
    for (var i = 0; i < files.length; i++) {
      var f = files[i], name = '“' + f.name + '”';
      if (f.state === 'up') return 'Not sent: ' + name + ' is still uploading.';
      if (f.state === 'failed') return 'Not sent: ' + name + ' didn’t upload. Retry or remove it.';
      if (f.state === 'gone' && !sent) return 'Not sent: pneu no longer has ' + name + '. Remove it, and attach it again if you want it.';
      if (!f.id) return 'Not sent: ' + name + ' didn’t finish uploading. Remove it, and attach it again if you want it.';
    }
    return '';
  }

  // fileNote is what f's chip says of it, or ''.
  function fileNote(f, sent) {
    var s = stateNote(f, sent);
    return f.inline ? 'in the text' + (s && ' · ' + s) : s;
  }
  function stateNote(f, sent) {
    if (f.state === 'up') return Math.floor((f.part || 0) * 100) + '%';
    if (f.state === 'failed') return f.why;
    if (f.state === 'gone') return sent ? 'no longer here' : 'no longer here: attach it again';
    return f.id ? '' : 'didn’t finish: attach it again';
  }

  // markGone gives each file the server doesn't hold its state, and takes it
  // from one it holds again; held is the ids GET /outbox answered.
  function markGone(files, held) {
    files.forEach(function (f) {
      if (f.id && held.indexOf(f.id) < 0) f.state = 'gone';
      else if (f.state === 'gone') f.state = '';
    });
  }

  // uploadError is what a chip says when its upload was answered with
  // status (0: no answer) and body. A client daemon answers for the link
  // itself, as JSON with link (internal/client/proxy.go).
  function uploadError(status, body) {
    if (status === 0) return 'the connection dropped';
    // The page is the server's, so a route it names and this daemon doesn't
    // know is this daemon's age.
    if (status === 404) return 'pneu on this machine is too old: run pneu update';
    if (status === 413) return 'too big';
    var v = null;
    try { v = JSON.parse(body); } catch (e) { /* the status says enough */ }
    if (v && v.link === 'not-sent') return 'can’t reach the server';
    if (v && v.link) return 'the server didn’t answer';
    return 'failed (HTTP ' + status + ')';
  }

  // ---- images in the text ---------------------------------------------------
  // An inline file shows where the body has its marker, "[image: <name>]"
  // alone on an unquoted line. The server has the same rule (outbox.go,
  // markerName); testdata/compose/inline.json holds the two to each other.

  function marker(name) { return '[image: ' + name + ']'; }

  // quoted is textbody.go's plainLines: a depth starts in the first column.
  function quoted(line) { return line.charAt(0) === '>'; }

  // markerName is the name line gives as a marker, or ''.
  function markerName(line) {
    var m = quoted(line) ? null : /^[ \t]*\[image: (.*)\][ \t]*$/.exec(line);
    return m ? m[1] : '';
  }

  // liveFiles is the draft's files as body stands: the attached, and the
  // inline it has a marker for. The rest are only the page's, for an undo.
  function liveFiles(body, files) {
    if (!files.some(function (f) { return f.inline; })) return files.slice();
    var named = String(body).replace(/\r\n?/g, '\n').split('\n').map(markerName);
    return files.filter(function (f) { return !f.inline || named.indexOf(f.name) >= 0; });
  }

  // imageName is the name an image called name goes inline under: one
  // outbox.go's fileName leaves as it is, with nothing in it that could end
  // a marker, and not among taken. \p{C} is wider than the server's list, so
  // a difference in Unicode versions can't matter.
  function imageName(name, type, taken) {
    name = String(name);
    name = name.slice(Math.max(name.lastIndexOf('/'), name.lastIndexOf('\\')) + 1)
      .replace(/\s+/g, ' ').replace(/[[\]]|\p{C}/gu, '');
    var ext = /\.[A-Za-z0-9]{1,5}$/.exec(name);
    var stem = ext ? name.slice(0, ext.index) : name;
    ext = ext ? ext[0] : '.' + type.slice('image/'.length);
    stem = Array.from(stem.trim()).slice(0, 60).join('').trim() || 'image';
    for (var n = 1; ; n++) {
      var s = stem + (n > 1 ? '-' + n : '') + ext;
      if (taken.indexOf(s) < 0) return s;
    }
  }

  // imageType is the type of one of the four inline images, from a file's
  // first bytes as the server judges them (outbox.go, rasterOf), or ''.
  function imageType(head) {
    var s = String.fromCharCode.apply(null, head);
    if (/^\x89PNG\r\n\x1a\n/.test(s)) return 'image/png';
    if (/^\xff\xd8\xff/.test(s)) return 'image/jpeg';
    if (/^GIF8[79]a/.test(s)) return 'image/gif';
    if (/^RIFF[^]{4}WEBPVP/.test(s)) return 'image/webp';
    return '';
  }

  // brittle: a letter typed at the head of text would unmake what it opens
  // with, a quote, its attribution or a marker.
  function brittle(text) {
    return /^(?:.*wrote:[ \t]*\n)?>/.test(text) || markerName(text.split('\n', 1)[0]) !== '';
  }

  // placeMarkers is the edit that puts names' markers in value at caret,
  // each on a line of its own: {at, text, caret: where it ends up}. A quoted
  // line, or another marker's, isn't split: they go after it. The caret ends
  // on the line after them, for on theirs the next letter typed would unmake
  // the marker, and at the head of a quote, its attribution or another marker
  // it would unmake that: there it gets a line of its own.
  function placeMarkers(value, caret, names) {
    var start = caret ? value.lastIndexOf('\n', caret - 1) + 1 : 0;
    var end = value.indexOf('\n', caret);
    if (end < 0) end = value.length;
    var line = value.slice(start, end);
    if (quoted(line) || markerName(line)) caret = end;
    var text = (/[^ \t]/.test(value.slice(start, caret)) ? '\n' : '') + names.map(marker).join('\n');
    if (/[^ \t]/.test(value.slice(caret, end)) || end === value.length || brittle(value.slice(end + 1))) {
      text += '\n';
      return { at: caret, text: text, caret: caret + text.length };
    }
    return { at: caret, text: text, caret: end + text.length + 1 };
  }

  // removeMarkers is the edit that takes name's markers out of value, their
  // lines with them: {start, end, text}, one edit however many, or null.
  function removeMarkers(value, name) {
    var r = null, at = 0, kept = '';
    value.split('\n').forEach(function (line) {
      var end = Math.min(at + line.length + 1, value.length);
      if (markerName(line) === name) {
        if (!r) r = { start: at, text: '' }; else r.text += kept;
        r.end = end;
        kept = '';
      } else if (r) kept += value.slice(at, end);
      at = end;
    });
    return r;
  }

  // caretAfter is where typing can go on in value once a marker's line is gone
  // from at: there, or at the end of the line above, or -1 when a letter would
  // spoil either.
  function caretAfter(value, at) {
    if (!brittle(value.slice(at))) return at;
    if (!at) return -1;
    var above = value.slice(value.lastIndexOf('\n', at - 2) + 1, at - 1);
    return at === 1 || !quoted(above) && !markerName(above) ? at - 1 : -1;
  }

  // trimEdit is the edit that puts text in place of value's [start, end), less
  // a newline both end in. Chromium 159 redoes a replacement that reaches the
  // end of the body without all but that newline.
  function trimEdit(value, start, end, text) {
    if (end > start && value.charAt(end - 1) === '\n' && text.slice(-1) === '\n') return { start: start, end: end - 1, text: text.slice(0, -1) };
    return { start: start, end: end, text: text };
  }

  // landAt is where images read since they were dropped go: the caret as it
  // was then, unless the body has changed since. was, now: {body, caret}.
  function landAt(was, now) { return was.body === now.body ? was.caret : now.caret; }

  // ---- pending send ---------------------------------------------------------
  // Submitting keeps the draft (with its id) and leaves a marker in
  // sessionStorage, {key: the draft's storage key, id: a second copy, at: of
  // its idAt too}. Only the send's own redirect (compose.go appends #sent to it) deletes the draft: leaving a
  // POST that never answered, by Back or a key, must not.

  var SENDING_KEY = 'pneu:sending';

  function parseMarker(json) {
    var v;
    try { v = JSON.parse(json); } catch (e) { return null; }
    if (!v || typeof v.key !== 'string' || v.key.indexOf(DRAFT_PREFIX) !== 0) return null;
    if (typeof v.id !== 'string' || !ID_RE.test(v.id)) v.id = '';
    if (typeof v.at !== 'number') v.at = 0;
    return v;
  }

  // settle decides what a page load does with a marker (null: none).
  // page: {sent: arrived by the send's redirect, compose: a compose page,
  // key: its draft key, error: it carries an error banner}. Returns
  // {drop: draft key to delete or null, clear: remove the marker, id: the
  // marker's copy of the draft id, for a draft that lost its own, or null}.
  function settle(marker, page) {
    var keep = { drop: null, clear: false, id: null };
    if (!marker) return keep;
    if (page.sent) return { drop: marker.key, clear: true, id: null };
    if (!page.compose || page.key !== marker.key) return keep; // the POST may still land
    // The server re-rendered a failed send, with its id: done.
    if (page.error) return { drop: null, clear: true, id: null };
    // Back on the draft without an answer: keep it. Its id makes a resend
    // the same send, which the server answers from its record if the
    // first went out after all.
    return { drop: null, clear: false, id: marker.id || null };
  }

  // discardDraft drops key's draft, and the pending-send marker when it is
  // this draft's: left, the next draft under key would take the discarded
  // id back from it (settle).
  function discardDraft(local, session, key) {
    try { local.removeItem(key); } catch (e) { /* nothing kept */ }
    try {
      var m = parseMarker(session.getItem(SENDING_KEY));
      if (m && m.key === key) session.removeItem(SENDING_KEY);
    } catch (e) { /* nothing kept */ }
  }

  var C = {
    htmlToText: htmlToText, quote: quote, tokenAt: tokenAt, replaceToken: replaceToken,
    parseDraft: parseDraft, sameFields: sameFields, prune: prune, draftID: draftID, sentBlock: sentBlock, takeDraft: takeDraft, takeFiles: takeFiles, noteSave: noteSave, pickAccount: pickAccount, saveDraft: saveDraft, ID_KEEP: ID_KEEP, persistForSend: persistForSend, capDrafts: capDrafts, submitDraft: submitDraft,
    parseFiles: parseFiles, filesJSON: filesJSON, filesSize: filesSize, sizeText: sizeText, refuseFile: refuseFile, sendBlock: sendBlock, fileNote: fileNote, markGone: markGone, uploadError: uploadError,
    liveFiles: liveFiles, imageName: imageName, imageType: imageType, placeMarkers: placeMarkers, removeMarkers: removeMarkers, caretAfter: caretAfter, trimEdit: trimEdit, landAt: landAt,
    MAX_FILES_BYTES: MAX_FILES_BYTES, MAX_FILES: MAX_FILES,
    parseMarker: parseMarker, settle: settle, discardDraft: discardDraft, SENDING_KEY: SENDING_KEY,
    DRAFT_PREFIX: DRAFT_PREFIX, DRAFT_CAP: DRAFT_CAP, FIELDS: FIELDS,
  };
  if (typeof module === 'object' && module.exports) { module.exports = C; return; }
  var Pneu = (root.Pneu = root.Pneu || {});
  Pneu.compose = C;

  function session(fn) { try { return fn(window.sessionStorage); } catch (e) { return null; } }
  function local(fn) { try { return fn(window.localStorage); } catch (e) { return null; } }
  function pendingSend() { return parseMarker(session(function (s) { return s.getItem(SENDING_KEY); })); }

  function apply(r) {
    if (r.drop) local(function (s) { s.removeItem(r.drop); });
    if (r.clear) session(function (s) { s.removeItem(SENDING_KEY); });
  }

  // The send's redirect: runs now, from <head>, before app.js reads the URL.
  if (location.hash === '#sent') {
    history.replaceState(history.state, '', location.pathname + location.search);
    apply(settle(pendingSend(), { sent: true }));
    // app.js's stored flash (its FLASH_KEY), shown when it loads just after.
    session(function (s) { s.setItem('pneu:flash', JSON.stringify({ text: 'Sent', at: Date.now() })); });
  }

  // ===========================================================================
  // Browser wiring. Everything below runs only on main.compose.

  function init() {
    var form = document.querySelector('main.compose form[data-draft-key]');
    if (!form) return;
    var el = {};
    FIELDS.forEach(function (f) { el[f] = form.elements.namedItem(f); });
    var bodyEl = el.body;
    var replying = !!(form.elements.namedItem('in_reply_to') || {}).value;
    var hadError = !!document.querySelector('main.compose .error');

    function flash(text, kind) { if (Pneu.flash) Pneu.flash(text, kind); }
    // Under a modal dialog the form is inert: its body can't take the focus,
    // which an edit needs.
    function modal() { return document.querySelector('dialog[open]'); }
    function afterModal(run) {
      var d = modal();
      if (d) d.addEventListener('close', function () { afterModal(run); }, { once: true });
      else run();
    }

    // ---- drafts ----

    var key = DRAFT_PREFIX + form.dataset.draftKey;
    var submitting = false;
    var saveTimer = 0;
    var store = local;
    var idEl = form.elements.namedItem('message_id');
    var idAt = Date.now();
    var sent = false; // submitted at least once: the draft keeps its id however it reads
    // files is the manifest, each entry with its chip's own state beside it.
    // Read before anything saves: a failed send's re-render saves at once,
    // and its files are the form's. Kept apart from the field, too: setting a
    // hidden input's value sets its defaultValue. An inline file whose marker
    // is gone stays in it, for an undo; live is the draft's.
    var filesEl = form.elements.namedItem('files');
    var files = liveFiles(bodyEl.value, parseFiles(filesEl ? filesEl.value : ''));
    var serverFiles = files.slice();
    var listEl = form.querySelector('ul.files');
    var attachBtn = form.querySelector('button.attach');
    var picker = form.querySelector('input.picker');
    var fromEl = form.querySelector('select[name=account]:not([disabled])');
    var had = false; // this page's draft is in storage, as far as it knows
    var following = false; // back from the cache and not edited since
    var note; // how the draft's files are stored (noteSave)
    var reading = []; // the drops and pastes whose first bytes are still being read (takeIn)

    function live() { return liveFiles(bodyEl.value, files); }

    function current() {
      var v = { account: fromEl ? fromEl.value : '', files: parseFiles(live()) };
      FIELDS.forEach(function (f) { v[f] = el[f] ? el[f].value : ''; });
      return v;
    }
    function server() {
      var v = { files: serverFiles };
      FIELDS.forEach(function (f) { v[f] = el[f] ? el[f].defaultValue : ''; });
      return v;
    }

    function save() {
      clearTimeout(saveTimer);
      if (submitting) return;
      following = false;
      var v = current();
      if (sameFields(v, server()) && !hadError && !sent) {
        store(function (s) { s.removeItem(key); });
        had = false;
        noteSave(note, filesJSON(v.files), true);
        return;
      }
      v.at = Date.now();
      if (idEl && idEl.value) { v.id = idEl.value; v.idAt = idAt; }
      v.sent = sent;
      var kept = store(function (s) { return saveDraft(s, key, v); }) === true;
      if (kept) had = true;
      if (noteSave(note, filesJSON(v.files), kept)) flash('This draft isn’t saved: the browser didn’t store it. Keep this window open, and free some browser storage to send.', 'error');
    }

    function saveSoon() { following = false; clearTimeout(saveTimer); saveTimer = setTimeout(save, 300); }

    // take puts the stored draft on the page (takeDraft), at load and, with
    // back, on a return from the back-forward cache. False: the page is done.
    var restored = false;
    function take(back) {
      reading = [];
      var mark = pendingSend();
      var pending = settle(mark, { compose: true, key: key, error: hadError && !back });
      apply(pending);
      var d = parseDraft(store(function (s) { return s.getItem(key); }));
      var t = takeDraft(d, { now: Date.now(), id: idEl ? idEl.value : '', idAt: idAt, marker: pending.id, markerAt: mark && mark.at, error: hadError && !back, had: had });
      if (t.leave) return false;
      var page = { id: idEl ? idEl.value : '', body: bodyEl.value, files: files };
      if (idEl) idEl.value = t.id;
      idAt = t.idAt;
      sent = t.sent;
      if (d) had = true;
      if (t.draft) {
        var same = sameFields(d, back ? current() : server());
        if (!same) {
          FIELDS.forEach(function (f) { if (el[f]) el[f].value = d[f]; });
          restored = true;
          flash('Draft restored');
        }
        if (!same || d.id !== page.id) files = takeFiles(d, page);
        var from = pickAccount(d.account, fromEl && fromEl.options);
        if (from) fromEl.value = from;
      }
      var stored = d ? filesJSON(liveFiles(d.body, d.files)) : '';
      note = { stored: stored, seen: stored };
      if (listEl) {
        listEl.textContent = '';
        files.forEach(function (f) { if (f.chip) drawChip(f); else makeChip(f); });
        showChips();
        checkHeld();
      }
      return true;
    }
    take(false);
    if (hadError) save();

    form.addEventListener('input', saveSoon);
    window.addEventListener('pagehide', function () {
      // The page may be back from the cache, its uploads not: each is an
      // entry that didn't finish, as the stored draft has it.
      dropUploads();
      reading = [];
      files.forEach(function (f) {
        if (f.state !== 'up') return;
        f.state = '';
        drawChip(f);
      });
      if (saveTimer) save();
    });
    var sendBtn = form.querySelector('button.send');
    var sendLabel = sendBtn ? sendBtn.textContent : '';
    function sending(on) {
      submitting = on;
      form.classList.toggle('sending', on);
      // inert, not disabled: disabled fields would drop out of the POST.
      form.inert = on;
      if (on) form.setAttribute('aria-busy', 'true'); else form.removeAttribute('aria-busy');
      if (sendBtn) sendBtn.textContent = on ? 'Sending' : sendLabel;
    }
    form.addEventListener('submit', function (e) {
      var block = sentBlock(sent, idAt, Date.now()) || (reading.length ? 'Not sent: an image is still being read.' : sendBlock(live(), sent));
      if (block) {
        e.preventDefault();
        flash(block, 'error');
        return;
      }
      if (filesEl) filesEl.value = filesJSON(live());
      // The draft, id and all, stays until the send's redirect lands
      // (settle); the server keeps the id's record from now. It must be on
      // disk first, or a reopened draft would be a second send.
      clearTimeout(saveTimer);
      var now = Date.now();
      var v = current();
      v.at = now;
      v.id = idEl ? idEl.value : '';
      v.idAt = sent ? idAt : now;
      v.sent = true;
      var ok = false;
      try { ok = submitDraft(window.localStorage, window.sessionStorage, key, v); } catch (err) { ok = false; }
      if (!ok) {
        e.preventDefault();
        flash('Not sent: pneu couldn’t save the draft first, so it couldn’t make sure it sends only once. Free some browser storage and try again.', 'error');
        return;
      }
      sent = true;
      had = true;
      idAt = v.idAt;
      arm(false);
      sending(true);
    });
    // A page back from the back-forward cache is editable again, on the
    // draft as stored. Never reload(): a failed send's page is a POST's
    // answer, and would prompt.
    window.addEventListener('pageshow', function (e) {
      if (!e.persisted) return;
      sending(false);
      following = true;
      retake();
    });
    // The page it came back from saves its last keystrokes as it goes, which
    // can be after this one is back.
    window.addEventListener('storage', function (e) {
      if (e.key === key && following && !submitting) retake();
    });
    function retake() {
      if (take(true)) { showCc(); return; }
      submitting = true; // no pagehide save
      form.inert = true;
      location.replace('/');
    }

    // ---- keys ----

    // Holding Ctrl (or Cmd) lights Send: Enter now sends. Any other key
    // pressed under it (Ctrl+C, Ctrl+A) is a different chord and unlights it
    // until the modifier is pressed again.
    function arm(on) { form.classList.toggle('armed', on && !submitting); }
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Control' || e.key === 'Meta') arm(!e.repeat || form.classList.contains('armed'));
      else if (e.key !== 'Enter') arm(false);
    });
    document.addEventListener('keyup', function (e) {
      if (e.key === 'Control' || e.key === 'Meta' || !(e.ctrlKey || e.metaKey)) arm(false);
    });
    window.addEventListener('blur', function () { arm(false); });

    // ---- discard ----

    // Discard drops the draft, its files with it, and leaves: back to where compose was opened
    // from, or the inbox when there is no page to go back to (a fresh window,
    // or a failed send's re-render, whose Back is the compose form again).
    function discard() {
      if (submitting) return;
      clearTimeout(saveTimer);
      submitting = true; // no pagehide save
      dropUploads();
      reading = [];
      discardDraft(store(function (s) { return s; }), session(function (s) { return s; }), key);
      // Whether or not the draft names any now: a removed file's bytes are
      // still there. keepalive: this page is leaving. One that doesn't
      // arrive is the sweep's.
      if (outbox()) fetch(outbox() + '/discard', { method: 'POST', credentials: 'same-origin', keepalive: true }).catch(function () {});
      if (history.length > 1 && !hadError) history.back();
      else location.replace('/');
    }
    var discardBtn = form.querySelector('button.discard');
    if (discardBtn) discardBtn.addEventListener('click', discard);
    // Esc in a field blurs it (app.js); Esc with nothing focused discards,
    // so a second Esc leaves.
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing) return;
      if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
      if (modal()) return;
      // The target, not activeElement: app.js has already blurred the field.
      var t = e.target;
      if (t && t.nodeType === 1 && t.closest('input, textarea, select')) return;
      e.preventDefault();
      discard();
    });

    form.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !e.isComposing) {
        e.preventDefault();
        if (submitting) return;
        if (form.requestSubmit) form.requestSubmit(); else form.submit();
        return;
      }
      // Enter in a one-line field would send the message; it never should.
      if (e.key === 'Enter' && !e.defaultPrevented && e.target.nodeName === 'INPUT') e.preventDefault();
    });

    // ---- Cc/Bcc ----

    var toggle = form.querySelector('button.ccbcc-toggle');
    var rows = [form.querySelector('.field.cc'), form.querySelector('.field.bcc')].filter(Boolean);
    function revealCc() {
      rows.forEach(function (r) { r.hidden = false; });
      if (toggle) toggle.hidden = true;
    }
    rows.forEach(function (r) {
      var input = r.querySelector('input');
      if (input && !input.value.trim()) r.hidden = true;
    });
    // showCc shows each row that has something in it.
    function showCc() {
      rows.forEach(function (r) {
        var input = r.querySelector('input');
        if (input && input.value.trim()) r.hidden = false;
      });
      if (toggle) toggle.hidden = !rows.some(function (r) { return r.hidden; });
    }
    showCc();
    if (toggle) {
      toggle.addEventListener('click', function () {
        revealCc();
        if (el.cc) el.cc.focus();
      });
    }

    // ---- caret ----

    if (replying) {
      bodyEl.focus();
      if (!restored) { bodyEl.setSelectionRange(0, 0); bodyEl.scrollTop = 0; }
    } else if (el.to && !el.to.value) {
      el.to.focus();
    }

    // ---- edits to the body ----

    var touched = false; // the body has an undo history to keep
    bodyEl.addEventListener('input', function () { touched = true; showChips(); pump(); });

    // edit puts text in place of the body's [start, end) as one step of its
    // undo, which setting .value would empty. The selection is the caller's
    // to set after; whatever had the focus has it again.
    var editing = false;
    function edit(start, end, text) {
      var v = bodyEl.value, want = v.slice(0, start) + text + v.slice(end);
      var t = trimEdit(v, start, end, text);
      start = t.start;
      end = t.end;
      text = t.text;
      var held = document.activeElement;
      editing = true;
      bodyEl.focus({ preventScroll: true });
      if (document.activeElement === bodyEl) {
        bodyEl.setSelectionRange(start, end); // also ends the step what was typed is in
        if (!text) document.execCommand('delete');
        else if (text.split('\n').length < 50) document.execCommand('insertText', false, text);
        // insertText takes a line at a time, each slower than the last: 4,000
        // took 40s in Chromium 159, and this 0.4s. With no "<" left it is text.
        else document.execCommand('insertHTML', false, text.replace(/&/g, '&amp;').replace(/</g, '&lt;'));
      }
      if (bodyEl.value !== want) { // refused: the text matters more than its undo
        bodyEl.value = want;
        bodyEl.dispatchEvent(new Event('input', { bubbles: true }));
      }
      if (held === document.body) bodyEl.blur();
      else if (held && held !== bodyEl) held.focus({ preventScroll: true });
      editing = false;
    }

    // toBody leaves the caret at at, in the focus unless another field has it.
    function toBody(at) {
      bodyEl.setSelectionRange(at, at);
      var f = document.activeElement;
      if (!f || !f.matches('input, select')) bodyEl.focus({ preventScroll: true });
    }

    // ---- HTML-only quote ----

    var quoteFrom = bodyEl.dataset.quoteFrom;
    if (quoteFrom && !restored && !hadError) {
      var tail = bodyEl.defaultValue.replace(/^\n+/, ''); // the attribution line
      fetch(quoteFrom, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
        .then(function (res) {
          if (!res.ok) throw new Error('HTTP ' + res.status);
          return res.json();
        })
        .then(function (data) {
          // Sanitize through mailframe.js's own pipeline (the same DOMPurify
          // config the frame uses, not a copy that could drift), then re-parse
          // its output in an inert DOMParser document: nothing in it loads or
          // runs, and only text is read back out.
          var built = Pneu.assembleMailDocument(data.html || '', data.cids || {},
            document.body.dataset.origin || location.origin);
          var doc = new DOMParser().parseFromString(built.srcdoc, 'text/html');
          var q = quote(htmlToText(doc.body));
          if (q) afterModal(function () { append(q); });
        })
        .catch(function (err) { flash('Could not quote the original: ' + err.message, 'error'); });
    }
    function append(q) {
      if (restored) return; // since, from the cache
      var v = bodyEl.value, was = current();
      // Untouched, or typed into above the attribution only: append.
      if (v !== bodyEl.defaultValue && v.slice(-tail.length) !== tail) return;
      var a = bodyEl.selectionStart, b = bodyEl.selectionEnd, top = bodyEl.scrollTop;
      if (touched) edit(v.length, v.length, q);
      else bodyEl.value = v + q;
      bodyEl.setSelectionRange(a, b);
      bodyEl.scrollTop = top;
      // Whatever else made this a draft (a file, a recipient), it was
      // saved without the quote, and a restored one isn't quoted again.
      if (!sameFields(was, server())) saveSoon();
    }

    // ---- files ----

    // outbox is this draft's, by the id it is sent under.
    function outbox() {
      var m = /^<([0-9a-f]{32})@/.exec(idEl ? idEl.value : '');
      return m ? '/outbox/' + m[1] : '';
    }

    if (attachBtn && picker && listEl) {
      attachBtn.addEventListener('click', function () { picker.click(); });
      picker.addEventListener('change', function () {
        var picked = Array.prototype.slice.call(picker.files);
        picker.value = ''; // the same file can be picked again
        picked.forEach(attach);
      });
    }

    function attach(file) {
      var no = refuseFile(live(), file);
      if (no) { flash(no, 'error'); return; }
      addFile({ name: file.name, type: file.type, size: file.size, inline: false, state: 'up', file: file });
      showChips();
      save();
      pump();
    }

    function addFile(f) {
      files.push(f);
      makeChip(f);
    }

    // takeIn puts the images among list in the text at the caret, by what
    // their first bytes say, and attaches the rest. Whatever takes the page
    // off this draft empties reading, and the answer is for nobody.
    function takeIn(list) {
      var was = { body: bodyEl.value, caret: bodyEl.selectionEnd };
      reading.push(was);
      Promise.all(list.map(function (file) {
        return file.slice(0, 16).arrayBuffer().then(function (b) { return imageType(new Uint8Array(b)); }, function () { return null; });
      })).then(function (types) {
        afterModal(function () { land(list, types, was); });
      });
    }
    function land(list, types, was) {
      var r = reading.indexOf(was);
      if (r < 0) return;
      reading.splice(r, 1);
      var images = [], rest = [];
      list.forEach(function (file, i) {
        if (types[i] === null) { flash('Not attached: “' + file.name + '” couldn’t be read.', 'error'); return; }
        if (!types[i]) { rest.push(file); return; }
        var no = refuseFile(live().concat(images), file);
        if (no) { flash(no, 'error'); return; }
        var f = { name: imageName(file.name, types[i], files.map(function (x) { return x.name; })), type: types[i], size: file.size, inline: true, state: 'up', file: file };
        addFile(f);
        images.push(f);
      });
      if (images.length) {
        var at = landAt(was, { body: bodyEl.value, caret: bodyEl.selectionEnd });
        var m = placeMarkers(bodyEl.value, at, images.map(function (f) { return f.name; }));
        edit(m.at, m.at, m.text);
        toBody(m.caret);
        save();
      }
      rest.forEach(attach);
    }

    // ---- drop and paste ----
    // The page takes every drop of files: one it left to the browser would
    // open the file in its place. During a send, or under a modal dialog,
    // one is taken and nothing comes of it. A URL dragged here is never
    // fetched.

    function carriesFiles(e) {
      return !!e.dataTransfer && Array.prototype.indexOf.call(e.dataTransfer.types, 'Files') >= 0;
    }
    // showDrop says what letting go would do: 'text', 'attach', or '' for
    // nothing. Mid-drag a file's bytes can't be read, so this goes by the
    // type it is given.
    function showDrop(what) {
      if (what) form.dataset.drop = what; else delete form.dataset.drop;
    }
    function dragOver(e) {
      if (!carriesFiles(e)) return;
      e.preventDefault();
      var no = submitting || modal();
      e.dataTransfer.dropEffect = no ? 'none' : 'copy';
      var image = Array.prototype.some.call(e.dataTransfer.items, function (i) { return i.kind === 'file' && RASTER.test(i.type); });
      showDrop(no ? '' : image && e.target === bodyEl ? 'text' : 'attach');
    }
    if (listEl) {
      document.addEventListener('dragenter', dragOver);
      document.addEventListener('dragover', dragOver);
      document.addEventListener('dragleave', function (e) { if (!e.relatedTarget) showDrop(''); });
      document.addEventListener('drop', function (e) {
        showDrop('');
        if (!carriesFiles(e)) return;
        e.preventDefault();
        if (submitting || modal()) return;
        var items = Array.prototype.filter.call(e.dataTransfer.items, function (i) { return i.kind === 'file'; });
        var list = Array.prototype.filter.call(e.dataTransfer.files, function (file, i) {
          var entry = items[i] && items[i].webkitGetAsEntry && items[i].webkitGetAsEntry();
          if (!entry || !entry.isDirectory) return true;
          flash('Not attached: “' + file.name + '” is a folder.', 'error');
          return false;
        });
        if (e.target === bodyEl) takeIn(list);
        else list.forEach(attach);
      });
      bodyEl.addEventListener('paste', function (e) {
        var c = e.clipboardData;
        if (!c || !c.files.length || Array.prototype.indexOf.call(c.types, 'text/plain') >= 0) return;
        e.preventDefault();
        takeIn(Array.prototype.slice.call(c.files));
      });
    }

    // checkHeld asks which of the draft's files the server still has. With
    // no answer the chips stand, and the send finds out.
    function checkHeld() {
      var asked = files.filter(function (f) { return f.id; });
      if (!asked.length || !outbox()) return;
      fetch(outbox(), { credentials: 'same-origin', headers: { Accept: 'application/json' } })
        .then(function (res) { return res.ok ? res.json() : null; })
        .then(function (v) {
          if (!v || !Array.isArray(v.ids)) return;
          markGone(asked, v.ids);
          asked.forEach(drawChip);
        })
        .catch(function () {});
    }

    // pump uploads one file at a time: a browser opens six connections to
    // a host, and the rest of the page needs some. An image taken out of the
    // text goes on uploading only while nothing waits for it.
    var upload = null;
    function pump() {
      if (submitting) return;
      var list = live();
      var f = list.filter(function (x) { return x.state === 'up' && !(upload && upload.f === x); })[0];
      if (!f || upload && list.indexOf(upload.f) >= 0) return;
      if (upload) {
        upload.f.part = 0;
        drawChip(upload.f);
        dropUploads();
      }
      var xhr = new XMLHttpRequest(); // fetch reports no upload progress
      upload = { f: f, xhr: xhr };
      function done(status) {
        if (!upload || upload.xhr !== xhr) return; // removed, discarded, or the page was left
        upload = null;
        var got = status === 200 ? parseFiles('[' + xhr.responseText + ']')[0] : null;
        // The marker has the name it was sent under, and the server may take
        // only an image there.
        var other = got && f.inline && (got.name !== f.name || got.type !== f.type);
        if (got && got.id && !other) {
          f.id = got.id;
          f.name = got.name;
          f.type = got.type;
          f.size = got.size;
          f.state = '';
          f.file = null;
        } else {
          f.state = 'failed';
          f.why = other ? 'the server didn’t take it as this image' : uploadError(status, xhr.responseText);
        }
        drawChip(f);
        save();
        pump();
      }
      xhr.upload.addEventListener('progress', function (e) {
        if (!upload || upload.xhr !== xhr || !e.lengthComputable || !e.total) return;
        f.part = e.loaded / e.total;
        drawChip(f);
      });
      xhr.addEventListener('load', function () { done(xhr.status); });
      xhr.addEventListener('error', function () { done(0); });
      xhr.open('POST', outbox() + '?name=' + encodeURIComponent(f.name));
      xhr.send(f.file); // its type goes as the Content-Type
    }

    function dropUploads() {
      var u = upload;
      upload = null;
      if (u) u.xhr.abort();
    }

    // removeFile takes f out of the draft and nothing else: another name may
    // share its bytes. One in the text goes by its markers, so an undo has
    // it back.
    function removeFile(f) {
      var shown = live(), i = shown.indexOf(f);
      var next = shown[i + 1] || shown[i - 1];
      function focusNext() { (next ? next.chip.remove : attachBtn).focus(); }
      if (f.inline) {
        var m = removeMarkers(bodyEl.value, f.name);
        if (!m) return;
        edit(m.start, m.end, m.text);
        var at = caretAfter(bodyEl.value, m.start);
        if (at < 0) focusNext(); else toBody(at);
        return;
      }
      if (i < 0) return;
      files.splice(files.indexOf(f), 1);
      if (upload && upload.f === f) dropUploads();
      showChips();
      focusNext();
      save();
      pump();
    }

    // showChips has the list show the live files' chips and no others. One
    // already there isn't moved: it may have the focus.
    function showChips() {
      if (!listEl) return;
      var list = live(), next = null;
      Array.prototype.slice.call(listEl.children).forEach(function (li) {
        if (!list.some(function (f) { return f.chip.li === li; })) li.remove();
      });
      for (var i = list.length - 1; i >= 0; i--) {
        var li = list[i].chip.li;
        if (li.parentNode !== listEl) listEl.insertBefore(li, next);
        next = li;
      }
      listEl.hidden = !list.length;
    }

    function makeChip(f) {
      var c = { li: document.createElement('li') };
      ['name', 'size', 'state'].forEach(function (k) {
        c[k] = document.createElement('span');
        c[k].className = k;
        c.li.appendChild(c[k]);
      });
      c.retry = button('retry', 'Retry', function () {
        f.state = 'up';
        f.part = 0;
        drawChip(f);
        c.remove.focus(); // Retry is gone from under the focus
        pump();
      });
      c.remove = button('remove', '×', function () { removeFile(f); });
      f.chip = c;
      drawChip(f);

      function button(cls, text, run) {
        var b = document.createElement('button');
        b.type = 'button';
        b.className = cls;
        b.textContent = text;
        b.addEventListener('click', run);
        c.li.appendChild(b);
        return b;
      }
    }

    function drawChip(f) {
      var c = f.chip;
      c.name.textContent = f.name;
      c.size.textContent = sizeText(f.size);
      c.state.textContent = fileNote(f, sent);
      c.li.className = f.state === 'up' ? 'up' : sendBlock([f], sent) ? 'stuck' : '';
      c.li.style.setProperty('--part', String(f.part || 0));
      c.retry.hidden = f.state !== 'failed';
      c.retry.setAttribute('aria-label', 'Retry ' + f.name);
      c.remove.setAttribute('aria-label', 'Remove ' + f.name + (f.inline ? ' from the text' : ''));
      c.remove.title = f.inline ? 'Remove from the text' : 'Remove';
      var thumb = !!f.id && f.state !== 'gone' && RASTER.test(f.type);
      if (thumb && !c.img) {
        c.img = document.createElement('img');
        c.img.alt = '';
        c.img.draggable = false; // dropped here, it would be another file
        c.img.addEventListener('error', function () { c.img.hidden = true; });
        c.img.src = outbox() + '/' + f.id;
        c.li.insertBefore(c.img, c.li.firstChild);
      } else if (!thumb && c.img) c.img.hidden = true;
    }

    // ---- address autocomplete ----

    Array.prototype.forEach.call(form.querySelectorAll('input[data-addresses]'), function (input) {
      autocomplete(input, input.dataset.addresses);
    });

    function autocomplete(input, url) {
      var list = document.createElement('ul');
      list.className = 'suggest';
      list.setAttribute('role', 'listbox');
      list.id = input.id + '-suggest';
      list.hidden = true;
      input.parentNode.appendChild(list);
      input.setAttribute('role', 'combobox');
      input.setAttribute('aria-autocomplete', 'list');
      input.setAttribute('aria-controls', list.id);
      input.setAttribute('aria-expanded', 'false');

      var timer = 0, ctl = null, options = [], active = -1;

      function close() {
        clearTimeout(timer);
        if (ctl) { ctl.abort(); ctl = null; }
        list.hidden = true;
        list.textContent = '';
        options = [];
        active = -1;
        input.setAttribute('aria-expanded', 'false');
        input.removeAttribute('aria-activedescendant');
      }

      function setActive(i) {
        if (!options.length) return;
        if (options[active]) options[active].li.classList.remove('active');
        active = (i + options.length) % options.length;
        var li = options[active].li;
        li.classList.add('active');
        li.setAttribute('aria-selected', 'true');
        options.forEach(function (o, j) { if (j !== active) o.li.setAttribute('aria-selected', 'false'); });
        input.setAttribute('aria-activedescendant', li.id);
        li.scrollIntoView({ block: 'nearest' });
      }

      function choose(i) {
        var o = options[i];
        if (!o) return;
        var r = replaceToken(input.value, tokenAt(input.value, input.selectionStart), o.value);
        close();
        input.value = r.value;
        input.setSelectionRange(r.caret, r.caret);
        saveSoon();
      }

      function show(q, found) {
        list.textContent = '';
        options = [];
        active = -1;
        found.slice(0, 8).forEach(function (s, i) {
          if (typeof s !== 'string') return;
          var li = document.createElement('li');
          li.setAttribute('role', 'option');
          li.id = list.id + '-' + i;
          li.textContent = s;
          li.addEventListener('mousedown', function (e) { e.preventDefault(); choose(options.indexOf(o)); });
          var o = { li: li, value: s };
          options.push(o);
          list.appendChild(li);
        });
        if (!options.length) { close(); return; }
        list.hidden = false;
        input.setAttribute('aria-expanded', 'true');
        setActive(0);
      }

      function lookup() {
        var tok = tokenAt(input.value, input.selectionStart);
        if (ctl) { ctl.abort(); ctl = null; }
        clearTimeout(timer);
        if (!tok.query) { close(); return; }
        timer = setTimeout(function () {
          var c = (ctl = new AbortController());
          fetch(url + '?q=' + encodeURIComponent(tok.query), {
            credentials: 'same-origin', headers: { Accept: 'application/json' }, signal: c.signal,
          }).then(function (res) {
            if (!res.ok) throw new Error('HTTP ' + res.status);
            return res.json();
          }).then(function (found) {
            if (c !== ctl || document.activeElement !== input) return;
            ctl = null;
            if (tokenAt(input.value, input.selectionStart).query !== tok.query) return;
            show(tok.query, Array.isArray(found) ? found : []);
          }).catch(function (err) {
            if (err && err.name === 'AbortError') return;
            close();
          });
        }, 150);
      }

      input.addEventListener('input', lookup);
      input.addEventListener('blur', function () { if (!editing) close(); });
      input.addEventListener('keydown', function (e) {
        if (list.hidden || e.isComposing) return;
        switch (e.key) {
          case 'ArrowDown': setActive(active + 1); break;
          case 'ArrowUp': setActive(active - 1); break;
          case 'Enter':
            if (e.ctrlKey || e.metaKey) return; // Ctrl+Enter still sends
            choose(active); break;
          case 'Tab':
            if (e.shiftKey || e.altKey || e.ctrlKey) return;
            choose(active); break;
          case 'Escape': close(); break;
          default: return;
        }
        e.preventDefault(); // app.js skips prevented keys, so Escape doesn't also blur
      });
    }
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})(this);
