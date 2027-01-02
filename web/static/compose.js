// compose.js — the browser half of reply and compose (internal/web/compose.go
// is the contract): the quote of an HTML original, address autocomplete, Cc/Bcc
// reveal, localStorage drafts, attachments and images in the text,
// Ctrl+Enter. On the phone the same page is the card (docs/phone-compose.md,
// section 8), which sends by fetch, and every online phone page settles a
// draft whose send it lost sight of (section 4).
//
// The top half is pure (no DOM, no fetch) and runs under node --test
// (web/compose.test.js). The bottom half wires it to main.compose and only
// runs in a browser. Every string it puts into the page goes through
// textContent, .value or, in the body, execCommand (edit).
(function (root) {
  'use strict';

  var tri = typeof module === 'object' && module.exports ? require('./triage.js') : (root.Pneu && root.Pneu.triage);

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
      if (text && href && href.charAt(0) !== '#' && !/^tel:/i.test(href) && text !== href && text !== bare) {
        // Right after the link's last word, before any break its blocks left:
        // the server makes the word and its note a link again (quotedLine).
        var end = /\s*$/.exec(out.s)[0];
        out.s = out.s.slice(0, out.s.length - end.length) + ' <' + href.replace(/\s+/g, '%20') + '>' + end;
      }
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

  // A draft is {fields…, account, files, at, id, idAt, sent, nonce, box,
  // rev}, and on the phone pending, told and reply (below, "the phone's
  // send"). account is the
  // From picked, '' on a reply, whose account is fixed, and absent from an
  // older draft; alone it makes no draft (sameFields). id is its draft id, the
  // form's message_id: the server's send log (compose.go, SendLog) answers
  // a repeat of it from its record instead of sending again, so it lives
  // with the draft and a reopened draft is the same send. sent is that it
  // has been submitted; idAt, when it first was, or until then when it was
  // minted. Never a later submit, which may not have reached the server: its
  // record would be older than the draft says. nonce names the draft
  // itself, minted when it is first stored and never again: a draft
  // deleted and made anew is another draft, whatever its id. box is
  // where its files wait in the outbox (outbox.go), the 32 hex digits of
  // its first id, kept for its whole life: a settle's new id doesn't move
  // them (docs/compose-files.md, "Where the bytes live").
  var ID_RE = /^<[0-9a-f]{32}@pneu\.[A-Za-z0-9.-]{1,253}>$/; // compose.go generatedIDRE
  var HEX32 = /^[0-9a-f]{32}$/;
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
    // The phone's: a pending send names the draft's own id.
    var p = parsePending(v.pending);
    if (p && v.id === p.id && v.sent) v.pending = p; else delete v.pending;
    if (!Object.prototype.hasOwnProperty.call(TOLD, v.told)) delete v.told;
    var r = v.reply;
    if (r && typeof r === 'object' && typeof r.inReplyTo === 'string' && typeof r.references === 'string') v.reply = { inReplyTo: r.inReplyTo, references: r.references };
    else delete v.reply;
    if (!(Number.isSafeInteger(v.rev) && v.rev > 0)) delete v.rev;
    if (typeof v.nonce !== 'string' || !HEX32.test(v.nonce)) delete v.nonce;
    if (typeof v.box !== 'string' || !HEX32.test(v.box)) delete v.box;
    return v;
  }

  // mintNonce is a new draft's name: 32 hex digits, random.
  function mintNonce() {
    var b = new Uint8Array(16);
    if (typeof crypto === 'object' && crypto && crypto.getRandomValues) crypto.getRandomValues(b);
    else for (var i = 0; i < b.length; i++) b[i] = Math.floor(Math.random() * 256);
    return Array.prototype.map.call(b, function (x) { return (x < 16 ? '0' : '') + x.toString(16); }).join('');
  }

  // boxOf is the outbox an id names: its 32 hex digits (outbox.go draftOf).
  function boxOf(id) {
    var m = /^<([0-9a-f]{32})@/.exec(String(id || ''));
    return m ? m[1] : '';
  }

  // ---- writing a draft: only over the version this page last had ----------
  // Two pages can hold one draft (two cards, a card and a list settling
  // it). Every write and deletion of a draft on the phone is
  // compare-and-write (the desk's are the last writer's, as before): the
  // page re-reads the stored draft and writes only if it is still the
  // version the page last read or wrote, by its stamp (its nonce, id, sent,
  // idAt, pending and rev, which every write moves on by one). On a mismatch
  // nothing is written and the page reconciles with what is stored: a
  // stale page never turns a sent draft back into an unsent one.

  // stamp names a stored draft's version ('' for none).
  function stamp(d) {
    if (!d) return '';
    return JSON.stringify([d.nonce || '', d.id || '', d.sent === true, typeof d.idAt === 'number' ? d.idAt : null, d.pending ? [d.pending.id, d.pending.at] : null, d.rev || 0]);
  }

  // putDraft stores next under key if the stored draft is still base's,
  // with the next rev, and reads it back: {ok: kept, moved: the stored
  // draft isn't base's (nothing written), draft: the stored one now, as
  // parsed}. The stored draft's nonce and box stay its own; a draft
  // stored where none was gets a new nonce, and next's box if it has one
  // (the phone's; the desk's outbox is its id's).
  // On the phone every call is under the drafts lock (draftLock).
  function putDraft(local, key, base, next) {
    var cur;
    try { cur = parseDraft(local.getItem(key)); } catch (e) { return { ok: false, moved: false, draft: null }; }
    if (stamp(cur) !== base) return { ok: false, moved: true, draft: cur };
    var n = Object.assign({}, next, { rev: (cur && cur.rev || 0) + 1 });
    delete n.nonce;
    delete n.box;
    var nonce = cur ? cur.nonce : mintNonce(), box = cur && cur.box || (HEX32.test(next.box || '') ? next.box : '');
    if (nonce) n.nonce = nonce;
    if (box) n.box = box;
    if (!saveDraft(local, key, n)) return { ok: false, moved: false, draft: cur };
    return { ok: true, moved: false, draft: parseDraft(JSON.stringify(n)) };
  }

  // removeDraft deletes key's draft if it is still base's: {ok, moved,
  // draft} as putDraft's.
  function removeDraft(local, key, base) {
    var cur;
    try { cur = parseDraft(local.getItem(key)); } catch (e) { return { ok: false, moved: false, draft: null }; }
    if (stamp(cur) !== base) return { ok: false, moved: true, draft: cur };
    try { local.removeItem(key); } catch (e) { return { ok: false, moved: false, draft: cur }; }
    return { ok: true, moved: false, draft: null };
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
  // or a reopened draft would send again under a new id. The desk's: its
  // writes are the last writer's, as they always were (the phone's are
  // putDraft's, below).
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
  // id back from it (settle). The desk's (the phone's Delete Draft is
  // removeDraft's, below).
  function discardDraft(local, session, key) {
    try { local.removeItem(key); } catch (e) { /* nothing kept */ }
    try {
      var m = parseMarker(session.getItem(SENDING_KEY));
      if (m && m.key === key) session.removeItem(SENDING_KEY);
    } catch (e) { /* nothing kept */ }
  }

  // ---- the phone's send (docs/phone-compose.md, sections 2 to 4) ----------
  // The card posts by fetch and reads JSON. Before the fetch goes out the
  // draft takes pending, {id, at}: the id the send carries and when. iOS
  // keeps localStorage when it kills the app, so pending outlives the page,
  // and every save carries it over. A draft with pending opens inert and is
  // settled first: POST /send/settle asks the server what became of the
  // draft as it stands, and never sends. Only a terminal answer clears
  // pending, and only while the stored draft still has the key, the id and
  // the pending.at it was asked for. told is the last terminal answer's
  // state, so a draft opened later says it; reply is In-Reply-To and
  // References, which the settle posts as the send did.

  var SETTLE_MS = 20000;  // each settle ends within this
  var AGAIN_MS = 2000;    // sending: asked again after this, while the page shows
  var AGAIN_MAX = 150;    // at most so many for one pending.at: the route's five minutes

  // TOLD: the terminal states a draft keeps, each with the desk's words
  // (compose.go's msg*; the card's alert), and what a list's toast says.
  // closed isn't one: /send answers it for an id a settle closed, and the
  // page settles, which answers not-sent with the id to go on with.
  var TOLD = {
    'sent-no-copy': 'Sent, but the local copy failed; check Sent in Gmail before retrying.',
    maybe: 'May have been sent: check Sent in Gmail. pneu won’t send this draft again; to send it anyway, copy the text, discard the draft and start again.',
    changed: 'This draft was already sent, or may have been, with different content: check Sent in Gmail.',
    'not-sent': 'Not sent: nothing went out. Send it again when you’re ready.',
  };
  var TOAST = {
    sent: 'Sent', 'sent-no-copy': 'Sent, but no local copy', maybe: 'May have been sent', changed: 'Not sent again', 'not-sent': 'Not sent',
  };
  var STATES = ['sent', 'sent-no-copy', 'maybe', 'changed', 'closed', 'not-sent', 'sending', 'duplicate', 'refused'];
  var CHECKING = 'Checking whether this was sent…';
  // CHANGED is what a card says when another page's write of its draft
  // took the place of edits it hadn't stored.
  var CHANGED = 'This draft changed in another window: this is what was saved there.';

  function parsePending(v) {
    return v && typeof v === 'object' && typeof v.id === 'string' && ID_RE.test(v.id) && typeof v.at === 'number' && isFinite(v.at) ? { id: v.id, at: v.at } : null;
  }

  // terminal: an answer that clears pending. sending, closed, refused, and
  // no answer at all don't.
  function terminal(state) { return state === 'sent' || Object.prototype.hasOwnProperty.call(TOLD, state); }

  // answer reads a /send or /send/settle answer: {state, status, dest,
  // error, at, id}, state '' for anything that isn't one (a transport
  // error's, a guard's page, a 503 with no body). dest is the server's,
  // taken only as a thread path; id only as a pneu id.
  function answer(status, text) {
    var v = null;
    try { v = JSON.parse(text); } catch (e) { v = null; }
    if (!v || typeof v !== 'object' || STATES.indexOf(v.state) < 0 || typeof status !== 'number') return { state: '' };
    var a = { state: v.state, status: status, dest: '', error: typeof v.error === 'string' ? v.error : '', at: typeof v.at === 'number' ? v.at : 0, id: '' };
    if (a.state === 'sent' && tri) a.dest = tri.threadPath(v.dest) || '';
    if (a.state === 'not-sent' && typeof v.id === 'string' && ID_RE.test(v.id)) a.id = v.id;
    return a;
  }

  // refusal: the card's own send was refused before anything was
  // reserved, by what the form said (a 4xx refused, or a duplicate). A
  // refused 503 (the log, the server stopping, a rejection it couldn't
  // record) isn't: the id may still be reserved, so pending stays and the
  // draft is settled.
  function refusal(a) {
    return a.state === 'duplicate' || a.state === 'refused' && a.status >= 400 && a.status < 500;
  }

  // matches: the stored draft d is still the one asked for, ref {id, at}.
  function matches(d, ref) {
    return !!(d && d.pending && ref && d.id === ref.id && d.pending.id === ref.id && d.pending.at === ref.at);
  }

  // afterAnswer is the stored draft d once answer a is taken (a terminal
  // one, or on the send's own path a refusal): {draft: what to store, or
  // null to delete it (sent), words: what the card says}. c is {now, prev:
  // {sent, idAt} before this send}.
  function afterAnswer(d, a, c) {
    if (a.state === 'sent') return { draft: null, words: '' };
    var n = JSON.parse(JSON.stringify(d));
    delete n.pending;
    delete n.told;
    switch (a.state) {
      case 'sent-no-copy': case 'maybe': case 'changed':
        // Gmail may have it: the id keeps answering from its record.
        n.told = a.state;
        return { draft: n, words: TOLD[a.state] };
      case 'not-sent':
        // Nothing went out under the id: /send's rejected id is free, and
        // a settle's answer names the one to go on with (the server has
        // moved the draft's files there).
        n.id = a.id || d.id;
        n.idAt = c.now;
        n.sent = false;
        n.told = a.state;
        return { draft: n, words: a.error || TOLD[a.state] };
      default: // a refusal: this send reserved nothing
        n.sent = !!(c.prev && c.prev.sent);
        n.idAt = c.prev && typeof c.prev.idAt === 'number' ? c.prev.idAt : n.idAt;
        return { draft: n, words: a.error || 'Not sent.' };
    }
  }

  // parseKey reads a draft's storage key: {kind, account, msgid}, or null.
  function parseKey(key) {
    var m = /^pneu:draft:(compose):([^:]+)$|^pneu:draft:(reply|forward):([^:]+):(.+)$/.exec(String(key));
    if (!m) return null;
    return m[1] ? { kind: 'compose', account: m[2], msgid: '' } : { kind: m[3], account: m[4], msgid: m[5] };
  }

  // draftURL is the card a draft opens in: a reply's, a forward's, or a
  // new message's under its account.
  function draftURL(key) {
    var k = parseKey(key);
    // A dot segment would resolve to another path than the card's.
    if (!k || /^\.\.?$/.test(k.account) || /^\.\.?$/.test(k.msgid)) return '';
    return k.kind !== 'compose' ? '/' + k.kind + '/' + encodeURIComponent(k.account) + '/' + encodeURIComponent(k.msgid) : '/compose?account=' + encodeURIComponent(k.account);
  }

  // cardFields is the form the phone posts for draft d under key, to /send
  // and to /send/settle alike, so the two hash the same: the account from
  // the key for a reply (whatever From says), else From's; the id pending
  // names, else the draft's; outbox, the draft's box, where its files are
  // whatever id it goes under.
  function cardFields(key, d) {
    var k = parseKey(key) || { kind: 'compose', account: '' };
    var r = d.reply || { inReplyTo: '', references: '' };
    return [
      ['account', k.kind === 'reply' ? k.account : d.account || k.account],
      ['to', d.to], ['cc', d.cc], ['bcc', d.bcc], ['subject', d.subject], ['body', d.body],
      ['files', filesJSON(liveFiles(d.body, d.files))],
      ['in_reply_to', r.inReplyTo], ['references', r.references],
      ['message_id', d.pending ? d.pending.id : d.id || ''],
      ['outbox', d.box || boxOf(d.id)],
      ['draft_key', String(key).slice(DRAFT_PREFIX.length)],
    ];
  }

  // MAX_FORM is the most a form may be, URL-encoded, as /send and
  // /send/settle read it (compose.go maxSendBody). Past it the server
  // couldn't read the form, nor a settle of it, so the card never stores
  // pending for one (formSize).
  var MAX_FORM = 4 << 20;
  function formSize(fields) { return new URLSearchParams(fields).toString().length; }

  // persistPending stores draft, pending and all, over base's version
  // (putDraft), and reads it back: {ok, moved, draft} as putDraft's, ok
  // false when the browser didn't keep it or it isn't this pending, and
  // then the send must not go. The desk's sessionStorage marker is the
  // desk's.
  function persistPending(local, key, base, draft) {
    if (!draft.pending) return { ok: false, moved: false, draft: null };
    var r = putDraft(local, key, base, draft);
    if (r.ok) {
      var back = null;
      try { back = parseDraft(local.getItem(key)); } catch (e) { back = null; }
      r.ok = !!(back && back.sent && matches(back, draft.pending) && stamp(back) === stamp(r.draft));
    }
    return r;
  }

  // pendingKeys is every stored draft with a send to settle.
  function pendingKeys(local) {
    var out = [];
    for (var i = 0; i < local.length; i++) {
      var k = local.key(i);
      if (!k || k.indexOf(DRAFT_PREFIX) !== 0) continue;
      var d = parseDraft(local.getItem(k));
      if (d && d.pending) out.push(k);
    }
    return out;
  }

  // cardBack is where the card goes back to: the page whose tap opened it,
  // from that tap's handoff ({at, card, back}) when it names this card
  // (here, its path and query) within tri.FROM_MS, or null.
  function cardBack(json, here, now) {
    var v = null;
    try { v = JSON.parse(json); } catch (e) { return null; }
    if (!v || typeof v !== 'object' || v.card !== here || typeof v.at !== 'number' || !tri) return null;
    var age = now - v.at;
    if (!(age >= 0 && age < tri.FROM_MS)) return null;
    return tri.fromURL(v.back) || (tri.threadPath(v.back) === v.back ? v.back : null);
  }

  // splitAddress is a suggestion as a row draws it: the name over the
  // address, or the address alone.
  function splitAddress(s) {
    var m = /^\s*(.*?)\s*<([^<>]*)>\s*$/.exec(String(s));
    if (!m || !m[1]) return { name: m ? m[2] : String(s).trim(), addr: '' };
    var name = m[1];
    if (/^".*"$/.test(name)) name = name.slice(1, -1).replace(/\\(.)/g, '$1');
    return { name: name, addr: m[2] };
  }

  // namesOf is an address field as one line says it: each name, or the
  // address where there is none.
  function namesOf(v) {
    return (String(v).match(/(?:"(?:\\.|[^"\\])*"|[^,"])+/g) || []).map(function (a) { return splitAddress(a).name; }).filter(Boolean).join(', ');
  }

  // sameAttempt: the stored draft d is still on attempt ref {id, at}.
  function sameAttempt(d, ref) {
    return !!(d && d.pending && ref && d.pending.id === ref.id && d.pending.at === ref.at);
  }

  // Settler settles the stored drafts with pending (section 4), with io:
  //   keys()          the keys of drafts with pending
  //   read(key)       the stored draft, parsed, or null
  //   lock(f)         runs f, a read-modify-write of drafts, under the
  //                   drafts lock (draftLock), at once where there is none
  //   write(key, d, base)  stores d over base's version (putDraft): the
  //                   draft stored, or null when it wasn't
  //   remove(key, base)    deletes it if still base's: true when it did
  //   post(fields)    POST /send/settle: a promise of {status, text},
  //                   rejected on a transport error or past SETTLE_MS
  //   later(f, ms), visible(), now()
  //   busy(key)       the card's own send for key is out and in sight
  //   told(key, a, res, d)   a terminal answer taken (res as afterAnswer,
  //                   its draft as stored; d the draft it was asked for),
  //                   or the cap's maybe told without clearing anything
  //                   (res null)
  // One settle at a time per draft, and none while an ask again is
  // waiting: a hello meanwhile starts nothing. Each is for one attempt,
  // the id and pending.at it asked about; once its answer is in, or none
  // comes, a draft sent again since (another attempt) is asked about at
  // once, or nothing would until the next hello. sending is asked again
  // AGAIN_MS later while the page shows, and only while the draft is
  // still on the attempt it was asked for: a timer is its attempt's, and
  // one the draft has left is retired, asks nothing, and holds back no
  // ask about the attempt the draft is on (which a hello, a return or
  // the card's own send starts). At most AGAIN_MAX asks for
  // one attempt, counted before each post; past that the draft is told
  // maybe once, while the stored draft is still the one asked about, and
  // asked no more until the page comes back from hidden (returned),
  // which counts every draft afresh. A transport error or no answer
  // changes nothing for its attempt until the next run (a hello, a
  // return). A draft past sentBlock is maybe without asking. Nothing here
  // posts /send.
  function Settler(io) {
    this.io = io;
    this.out = Object.create(null);   // key → the attempt a settle is out for, {id, at}
    this.wait = Object.create(null);  // key → the attempt an ask again is scheduled for, {id, at}
    this.tries = Object.create(null); // key → {id, at, n: posted, told: the cap's maybe said}
  }
  Settler.prototype.run = function () {
    var self = this;
    this.io.keys().forEach(function (k) { self.one(k); });
  };
  // returned: the page is back from hidden; every draft is asked afresh
  // at the next run, its count from nothing.
  Settler.prototype.returned = function () {
    this.tries = Object.create(null);
  };
  Settler.prototype.one = function (key) {
    var io = this.io, self = this;
    if (this.out[key] || io.busy(key)) return;
    var d = io.read(key);
    var w = this.wait[key];
    if (w && sameAttempt(d, w)) return; // its ask again is waiting
    this.wait[key] = null;               // any other is retired
    if (!d || !d.pending) return;
    var ref = { id: d.pending.id, at: d.pending.at }, base = stamp(d);
    if (sentBlock(d.sent, d.idAt, io.now())) { this.take(key, ref, base, { state: 'maybe' }, d); return; }
    var t = this.tries[key];
    if (!t || t.id !== ref.id || t.at !== ref.at) t = this.tries[key] = { id: ref.id, at: ref.at, n: 0, told: false };
    if (t.n >= AGAIN_MAX) {
      // d is the stored draft, just read: the one the asks were about.
      if (!t.told) { t.told = true; io.told(key, { state: 'maybe' }, null, d); }
      return;
    }
    t.n++;
    this.out[key] = ref;
    io.post(cardFields(key, d)).then(function (r) {
      self.out[key] = null;
      var a = answer(r && r.status, r && r.text);
      if (terminal(a.state)) { self.take(key, ref, base, a, d); return; }
      if (self.next(key, ref) || a.state !== 'sending') return;
      if (self.tries[key] === t && t.n >= AGAIN_MAX) { self.one(key); return; } // the cap: maybe, if still this draft
      if (!io.visible()) return;
      var again = self.wait[key] = { id: ref.id, at: ref.at };
      io.later(function () {
        if (self.wait[key] !== again) return; // retired
        self.wait[key] = null;
        // Only for the attempt it was set for: another is not this
        // timer's to ask about.
        if (io.visible() && sameAttempt(io.read(key), again)) self.one(key);
      }, AGAIN_MS);
    }, function () {
      self.out[key] = null;
      self.next(key, ref);
    });
  };
  // next asks about key's draft at once when it has been sent again
  // since ref was asked about (another attempt), and says whether it was.
  Settler.prototype.next = function (key, ref) {
    var d = this.io.read(key);
    if (!d || !d.pending || d.pending.id === ref.id && d.pending.at === ref.at) return false;
    this.one(key);
    return true;
  };
  // take applies terminal answer a to key's draft, under the drafts lock,
  // if it is still the send asked about; the write is over base, the
  // version asked about, or nothing. An answer for an attempt the draft
  // has left asks about the one it is on.
  Settler.prototype.take = function (key, ref, base, a, asked) {
    var io = this.io, self = this;
    io.lock(function () {
      var cur = io.read(key);
      if (!matches(cur, ref)) { self.next(key, ref); return; }
      var res = afterAnswer(cur, a, { now: io.now(), prev: null });
      if (res.draft) {
        var stored = io.write(key, res.draft, base);
        if (!stored) return;
        res.draft = stored;
      } else if (!io.remove(key, base)) return;
      delete self.tries[key];
      io.told(key, a, res, asked);
    });
  };

  var C = {
    htmlToText: htmlToText, quote: quote, tokenAt: tokenAt, replaceToken: replaceToken,
    parseDraft: parseDraft, sameFields: sameFields, prune: prune, draftID: draftID, sentBlock: sentBlock, takeDraft: takeDraft, takeFiles: takeFiles, noteSave: noteSave, pickAccount: pickAccount, saveDraft: saveDraft, ID_KEEP: ID_KEEP, persistForSend: persistForSend, capDrafts: capDrafts, submitDraft: submitDraft,
    parseFiles: parseFiles, filesJSON: filesJSON, filesSize: filesSize, sizeText: sizeText, refuseFile: refuseFile, sendBlock: sendBlock, fileNote: fileNote, markGone: markGone, uploadError: uploadError,
    liveFiles: liveFiles, imageName: imageName, imageType: imageType, placeMarkers: placeMarkers, removeMarkers: removeMarkers, caretAfter: caretAfter, trimEdit: trimEdit, landAt: landAt,
    MAX_FILES_BYTES: MAX_FILES_BYTES, MAX_FILES: MAX_FILES,
    parseMarker: parseMarker, settle: settle, discardDraft: discardDraft, SENDING_KEY: SENDING_KEY,
    DRAFT_PREFIX: DRAFT_PREFIX, DRAFT_CAP: DRAFT_CAP, FIELDS: FIELDS,
    SETTLE_MS: SETTLE_MS, AGAIN_MS: AGAIN_MS, AGAIN_MAX: AGAIN_MAX, TOLD: TOLD, TOAST: TOAST, CHECKING: CHECKING,
    parsePending: parsePending, terminal: terminal, answer: answer, refusal: refusal, matches: matches, afterAnswer: afterAnswer,
    stamp: stamp, putDraft: putDraft, removeDraft: removeDraft,
    parseKey: parseKey, draftURL: draftURL, cardFields: cardFields, persistPending: persistPending, MAX_FORM: MAX_FORM, formSize: formSize,
    mintNonce: mintNonce, boxOf: boxOf,
    pendingKeys: pendingKeys, cardBack: cardBack, namesOf: namesOf, splitAddress: splitAddress, Settler: Settler,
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

  // ---- the phone: settling, on every online page (section 4) --------------
  // app.js calls settleAll at each hello of the page's stream (resume.js):
  // the load's, a return's and a reconnect's. The local inbox's shell
  // loads none of this, so a pending draft waits for an online page.

  var phone = document.documentElement.hasAttribute('data-phone');
  var cards = Object.create(null); // key → the card on this page: {busy(), told(a, res)}
  var toastFn = null;              // a list's or a thread's toast, or null
  var settler = null;
  var FROM_KEY = 'pneu:from';      // a tap's handoff (touch.js), here the card's
  var POP_KEY = 'pneu:pop';        // a page's record for the next, here the card's fall

  // ---- the drafts lock (piece 2's second review, 1) ----
  // localStorage reads and writes aren't atomic across a browser's pages,
  // so on the phone every read-modify-write of a draft (a save, a send's
  // pending, an answer taken, a deletion, the prune a save makes) runs
  // inside one exclusive Web Lock, reading the stored draft again inside
  // it. A page's own requests are granted in the order it made them. The
  // desk keeps its synchronous path, which its form's submit needs. A
  // phone without Web Locks (iOS before 15.4) saves as before but never
  // sends (NO_LOCKS): nothing pending can come of it.
  var DRAFT_LOCK = 'pneu:drafts';
  var NO_LOCKS = 'Not sent: this browser can’t send safely from here (it has no Web Locks). Update it, or send from the desk.';
  function hasLocks() {
    var n = typeof navigator === 'object' ? navigator : null;
    return !!(n && n.locks && typeof n.locks.request === 'function');
  }
  // draftLock runs f under the drafts lock on the phone, and at once on
  // the desk or without Web Locks. f is synchronous: all of its reads and
  // writes are inside the one hold.
  function draftLock(f) {
    if (!phone || !hasLocks()) { f(); return; }
    navigator.locks.request(DRAFT_LOCK, { mode: 'exclusive' }, function () { f(); });
  }

  // postForm posts fields URL-encoded and asks for JSON: {status, text},
  // rejected on a transport error, a redirect, or past ms (0: none).
  function postForm(url, fields, ms) {
    var ctl = new AbortController();
    var timer = ms ? setTimeout(function () { ctl.abort(); }, ms) : 0;
    var h = { Accept: 'application/json' };
    if (Pneu.writeHeaders) h = Pneu.writeHeaders(h);
    var done = function () { clearTimeout(timer); };
    return fetch(url, { method: 'POST', credentials: 'same-origin', redirect: 'error', headers: h, body: new URLSearchParams(fields), signal: ctl.signal })
      .then(function (res) { return res.text().then(function (text) { done(); return { status: res.status, text: text }; }); })
      .catch(function (err) { done(); throw err; });
  }

  function theSettler() {
    if (settler) return settler;
    settler = new Settler({
      keys: function () { return local(pendingKeys) || []; },
      read: function (k) { return parseDraft(local(function (s) { return s.getItem(k); })); },
      lock: draftLock,
      write: function (k, d, base) {
        var r = local(function (s) { return putDraft(s, k, base, d); });
        return r && r.ok ? r.draft : null;
      },
      remove: function (k, base) {
        var r = local(function (s) { return removeDraft(s, k, base); });
        return !!(r && r.ok);
      },
      post: function (fields) { return postForm('/send/settle', fields, SETTLE_MS); },
      later: function (f, ms) { return setTimeout(f, ms); },
      visible: function () { return document.visibilityState === 'visible'; },
      now: Date.now,
      busy: function (k) { return !!(cards[k] && cards[k].busy()); },
      told: function (k, a, res, d) {
        if (cards[k]) cards[k].told(a, res, d);
        else toast(k, a, d);
      },
    });
    return settler;
  }

  // settleAll settles every stored draft with pending. opts.toast(text,
  // action) is a list's or a thread's: one toast for each terminal answer.
  function settleAll(opts) {
    if (!phone) return;
    toastFn = opts && opts.toast || null;
    theSettler().run();
  }
  // A return from hidden asks a draft past the cap afresh, at the hello
  // that follows it.
  if (phone) {
    document.addEventListener('visibilitychange', function () {
      if (settler && document.visibilityState === 'visible') settler.returned();
    });
  }

  function toast(key, a, d) {
    if (!toastFn) return;
    var subject = d && typeof d.subject === 'string' ? d.subject.trim() : '';
    var text = (TOAST[a.state] || TOAST.maybe) + (subject ? ': ' + subject : '');
    var url = a.state === 'sent' ? '' : draftURL(key);
    toastFn(text, a.state === 'sent' ? '' : 'error', url ? { label: 'Open', run: function () { openCard(url); } } : null);
  }

  // openCard goes to the card at url, leaving the handoff it rises by and
  // goes back by (touch.js revealType, cardBack): only to a card's path on
  // this origin, as resolved, whatever a stored key made of it.
  function openCard(url) {
    var t = root.Pneu && root.Pneu.touch, u = null;
    try { u = new URL(url, location.href); } catch (e) { return; }
    if (!t || u.origin !== location.origin || !t.cardPath(u.pathname)) return;
    var to = u.pathname + u.search;
    session(function (s) { s.setItem(FROM_KEY, JSON.stringify({ at: Date.now(), card: to, back: location.pathname + location.search })); });
    location.href = to;
  }

  C.settleAll = settleAll;
  C.openCard = openCard;

  // The send's redirect: runs now, from <head>, before app.js reads the URL.
  // The desk's alone: the phone sends by fetch, and a #sent there is
  // nobody's.
  if (!phone && location.hash === '#sent') {
    history.replaceState(history.state, '', location.pathname + location.search);
    apply(settle(pendingSend(), { sent: true }));
    // app.js's stored flash (its FLASH_KEY), shown when it loads just after.
    session(function (s) { s.setItem('pneu:flash', JSON.stringify({ text: 'Sent', at: Date.now(), ico: 'tick', from: 'send' })); });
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
    // The phone's card (section 8): only Send's tap sends, by fetch.
    var card = phone && form.closest('main.card') ? form.closest('main.card') : null;
    var touch = Pneu.touch || null;
    var titleEl = card && form.querySelector('.top .title'), titleText = titleEl ? titleEl.textContent : '';
    var noteEl = card && form.querySelector('p.note'), fieldsEl = card && form.querySelector('.fields');
    var noteText = '';  // what the card's alert says: a refusal, or the last terminal answer's words
    var capped = '';    // the settle gave up asking: maybe, said without clearing anything
    var sendOut = null; // the card's own send, out: {ref, hid: the page has been hidden since}
    var leaving = false;
    var discarded = false; // nothing writes this draft again
    var quoteDead = false; // a send has been tried: no quote lands
    var opened = null;  // the draft as the card opened, for Cancel's "unchanged"
    var fromAddr = card ? form.querySelector('.from-addr') : null;

    function flash(text, kind) { if (Pneu.flash) Pneu.flash(text, kind); }
    // sendingToast: the toast while a send is out (toast.js), gone with it.
    var toasting = false;
    function sendingToast(on) {
      if (on === toasting) return;
      toasting = on;
      if (on && Pneu.flash) Pneu.flash('Sending…', '', null, 0, { ico: 'send', busy: -1 });
      else if (!on && Pneu.hideFlash) Pneu.hideFlash();
    }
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
    var base = '';   // the stored draft's version (stamp) this page last read or wrote
    var nonce = '';  // and that draft's nonce: which draft it is
    var box = '';    // the card's outbox: the draft's box, where its files are
    var dirty = false; // the fields were edited since the page last read or wrote the draft
    var following = false; // back from the cache and not edited since
    var note; // how the draft's files are stored (noteSave)
    var reading = []; // the drops and pastes whose first bytes are still being read (takeIn)

    function live() { return liveFiles(bodyEl.value, files); }

    // adopt makes d (or null) the version this page last read or wrote.
    function adopt(d) {
      base = stamp(d);
      nonce = d && d.nonce || '';
    }
    function storedDraft() { return parseDraft(store(function (s) { return s.getItem(key); })); }

    // The phone's send state, carried by every save (section 4): pending,
    // the send that may be out; told, the last terminal answer's state.
    var pending = null, told = '';
    function replyOf() {
      return { inReplyTo: (form.elements.namedItem('in_reply_to') || {}).value || '', references: (form.elements.namedItem('references') || {}).value || '' };
    }

    function current() {
      var v = { account: fromEl ? fromEl.value : '', files: parseFiles(live()) };
      FIELDS.forEach(function (f) { v[f] = el[f] ? el[f].value : ''; });
      if (card) {
        if (pending) v.pending = { id: pending.id, at: pending.at };
        if (told) v.told = told;
        v.reply = replyOf();
        if (box) v.box = box;
      }
      return v;
    }
    function server() {
      var v = { files: serverFiles };
      FIELDS.forEach(function (f) { v[f] = el[f] ? el[f].defaultValue : ''; });
      return v;
    }

    // save stores the draft as the page has it. On the phone it is over
    // the version this page last read or wrote (putDraft), under the
    // drafts lock, taking the page as it is when the lock is granted: one
    // another page has changed since is reconciled with, never written
    // over. The desk's is the last writer's, as it always was (deskSave).
    function save() {
      clearTimeout(saveTimer);
      saveTimer = 0;
      if (!card) { deskSave(); return; }
      if (discarded || submitting || pending) return;
      following = false;
      draftLock(saveLocked);
    }
    function deskSave() {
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
    function saveLocked() {
      clearTimeout(saveTimer);
      saveTimer = 0;
      // While the card's draft is checked the stored one, pending and all,
      // is the draft: nothing here can change, and a settle elsewhere may
      // have cleared what this page would write back. A discarded draft is
      // never written again.
      if (discarded || submitting || pending) return;
      var v = current(), r, was = { base: base, box: box };
      if (sameFields(v, server()) && !hadError && !sent) {
        r = store(function (s) { return removeDraft(s, key, base); });
        if (r && r.moved) { reconcileLocked(); return; }
        if (r && r.ok) {
          adopt(null);
          dirty = false;
          // A draft made here next is another, its box its own first id's.
          box = boxOf(idEl ? idEl.value : '');
          owned(was);
        }
        had = false;
        noteSave(note, filesJSON(v.files), true);
        return;
      }
      v.at = Date.now();
      if (idEl && idEl.value) { v.id = idEl.value; v.idAt = idAt; }
      v.sent = sent;
      r = store(function (s) { return putDraft(s, key, base, v); });
      if (r && r.moved) { reconcileLocked(); return; }
      var kept = !!(r && r.ok);
      if (kept) { had = true; adopt(r.draft); dirty = false; owned(was); }
      if (noteSave(note, filesJSON(v.files), kept)) flash('This draft isn’t saved: the browser didn’t store it. Keep this window open, and free some browser storage to send.', 'error');
    }

    // A Send waiting for the lock and an open Delete Draft sheet are bound
    // to the version (and box) the card showed when they were asked for
    // (sendAsk, sheetAt). owned: the card's own save moved it from was,
    // so what they are bound to is what it wrote.
    var sendAsk = null, sheetAt = null;
    function owned(was) {
      [sendAsk, sheetAt].forEach(function (b) {
        if (b && b.base === was.base && b.box === was.box) { b.base = base; b.box = box; }
      });
    }

    function saveSoon() { following = false; dirty = true; clearTimeout(saveTimer); saveTimer = setTimeout(save, 300); }

    // reconcile takes what another page did to this draft, when the stored
    // draft is no longer the version this page last read or wrote. A page
    // whose fields were edited since keeps them only over the same draft
    // (its nonce) unsent, writing them over it (mine, keep); anything
    // else, another draft under the key or one sent or pending, it takes
    // whole, saying so when its own edits are gone. A send of the card's
    // own whose draft has moved on is retired. Under the drafts lock: it
    // may write. The card's alone: the desk takes another window's write
    // only back from the cache (following), as it always did.
    function reconcile() {
      if (leaving || discarded) return;
      draftLock(reconcileLocked);
    }
    function reconcileLocked() {
      if (leaving || discarded) return;
      var d = storedDraft();
      if (stamp(d) === base) return;
      if (mine(d)) { keep(d); return; }
      var lost = dirty;
      if (!retake() || !lost) return;
      changed(CHANGED);
    }
    // mine: the card's unsaved edits are of d, the same draft (its nonce),
    // neither sent nor pending.
    function mine(d) {
      return !!d && dirty && !d.sent && !d.pending && !submitting && (d.nonce || '') === nonce;
    }
    // keep writes the card's own edits over d (mine), taking its version.
    function keep(d) {
      if (stamp(d) !== base) {
        adopt(d);
        var id = draftID(d, Date.now());
        if (idEl && id) { idEl.value = id; idAt = d.idAt; }
        sent = false;
      }
      saveLocked();
    }
    // changed says why the card shows what it does now. The alert says
    // Checking while the stored draft is pending: then it is the toast.
    function changed(text) {
      if (pending) flash(text, 'error');
      else say(text);
    }

    // retire drops the card's own send: its answer, whenever it comes, is
    // for nobody (sendDone), and the card is no longer sending.
    function retire() {
      sendOut = null;
      submitting = false;
    }

    // take puts the stored draft on the page (takeDraft), at load and, with
    // back, on a return from the back-forward cache. False: the page is done.
    var restored = false, heldAsk = 0;
    function take(back) {
      reading = [];
      var mark = card ? null : pendingSend();
      var marked = settle(mark, { compose: true, key: key, error: hadError && !back });
      apply(marked);
      var d = storedDraft();
      var t = takeDraft(d, { now: Date.now(), id: idEl ? idEl.value : '', idAt: idAt, marker: marked.id, markerAt: mark && mark.at, error: hadError && !back, had: had });
      if (t.leave) return false;
      var page = { id: idEl ? idEl.value : '', body: bodyEl.value, files: files };
      if (idEl) idEl.value = t.id;
      idAt = t.idAt;
      sent = t.sent;
      if (d) had = true;
      adopt(d);
      box = d && d.box || boxOf(t.id);
      dirty = false;
      if (sendOut && !matches(d, sendOut.ref)) retire();
      // Read first: a draft whose send may be out is checked before
      // anything is editable or sendable.
      pending = card && d && d.pending && d.id === t.id ? d.pending : null;
      told = card && d && d.told && d.id === t.id ? d.told : '';
      noteText = told ? TOLD[told] : '';
      capped = '';
      if (t.draft) {
        var same = sameFields(d, back ? current() : server());
        if (!same) {
          FIELDS.forEach(function (f) { if (el[f]) el[f].value = d[f]; });
          restored = true;
          if (!card) flash('Draft restored');
        }
        if (!same || d.id !== page.id) files = takeFiles(d, page);
        var from = pickAccount(d.account, fromEl && fromEl.options);
        if (from) fromEl.value = from;
      }
      showFrom();
      var stored = d ? filesJSON(liveFiles(d.body, d.files)) : '';
      note = { stored: stored, seen: stored };
      if (listEl) {
        listEl.textContent = '';
        files.forEach(function (f) { if (f.chip) drawChip(f); else makeChip(f); });
        showChips();
        checkHeld();
      }
      if (card) cardState();
      return true;
    }
    take(false);
    if (hadError) save();

    // ---- the card (section 8) ----

    // showFrom has the folded row say the From the select has: at load,
    // when a restored draft sets it, and when it is changed.
    function showFrom() {
      if (!fromAddr || !fromEl) return;
      var o = fromEl.options[fromEl.selectedIndex];
      fromAddr.textContent = o ? o.textContent : '';
    }

    // recipients: someone to send it to, as Send's tap needs.
    function recipients() {
      return ['to', 'cc', 'bcc'].some(function (f) { return el[f] && el[f].value.trim() !== ''; });
    }

    // cardState draws the card as it stands: while a send is out the title
    // says so, and while one is out or the draft is being checked
    // (pending) the fields are inert and the alert says which. Send is off
    // then, with no recipient, and while a file uploads or is read. Cancel
    // stays: a draft may be dropped whatever its send is doing. From Send's
    // tap until the lock is granted (sendAsk) the fields are inert too, so
    // nothing but another page's write can change what the tap sends.
    function cardState() {
      if (!card) return;
      var busy = submitting || !!pending || !!sendAsk;
      card.classList.toggle('sending', submitting);
      sendingToast(submitting);
      card.classList.toggle('checking', !!pending && !submitting);
      if (fieldsEl) fieldsEl.inert = busy;
      if (busy) form.setAttribute('aria-busy', 'true'); else form.removeAttribute('aria-busy');
      var clip = form.querySelector('button.attach'), send = form.querySelector('button.send');
      if (clip) clip.disabled = busy;
      if (send) send.disabled = busy || !recipients() || reading.length > 0 || live().some(function (f) { return f.state === 'up'; });
      // The cap's maybe shows whatever else is so: with the card's own
      // fetch never answering, it is all there is to say.
      var text = capped || (submitting ? '' : pending ? CHECKING : noteText);
      if (noteEl) {
        noteEl.textContent = text;
        noteEl.hidden = !text;
      }
    }

    // say puts text in the card's alert, or the desk's toast.
    function say(text) {
      if (!card) { flash(text, 'error'); return; }
      noteText = text;
      cardState();
    }

    // grow lets the body grow with its text, never shrink under the finger.
    function grow() {
      if (card && bodyEl.scrollHeight > bodyEl.clientHeight) bodyEl.style.height = bodyEl.scrollHeight + 'px';
    }

    // lastList is the way back with no page to name: app.js's.
    function lastList() { return Pneu.storedView ? Pneu.storedView() : '/'; }

    // leaveCard goes back the way the card came: to the page this entry
    // says opened it, else to to, or the last list. It leaves the record
    // the page it lands on falls by (touch.js revealType).
    function leaveCard(to) {
      leaving = true;
      var st = history.state, back = st && typeof st.cardFrom === 'string' ? tri.fromURL(st.cardFrom) || tri.threadPath(st.cardFrom) : null;
      var traverse = !to && !!back && history.length > 1;
      var go = traverse ? back : to || lastList();
      session(function (s) { s.setItem(POP_KEY, JSON.stringify({ at: Date.now(), fall: go })); });
      if (traverse) history.back();
      else location.replace(go);
    }

    // took shows terminal answer a, res as afterAnswer made it (null: a
    // maybe told with nothing cleared), the stored draft already its. A
    // settle that answers takes over from the card's own fetch, which is
    // retired. asked is the draft a settle asked about: when the card
    // wasn't showing that version (another page's send it hadn't heard
    // of), the card takes the stored draft whole, fields and all.
    function took(a, res, asked) {
      if (!res) { capped = TOLD.maybe; cardState(); return; }
      if (res.draft && asked && stamp(asked) !== base) {
        var lost = dirty;
        if (!retake()) return;
        noteText = res.words;
        if (lost) say(CHANGED); else cardState();
        return;
      }
      retire();
      if (!res.draft) {
        // Sent: its thread, or the last list, with the desk's toast.
        submitting = true; // no pagehide save
        base = '';
        session(function (s) { s.setItem('pneu:flash', JSON.stringify({ text: 'Sent', at: Date.now(), ico: 'tick', from: 'send' })); });
        leaveCard(tri.threadPath(a.dest) || lastList());
        return;
      }
      var d = res.draft;
      adopt(d);
      dirty = false;
      if (idEl) idEl.value = d.id;
      idAt = d.idAt;
      sent = d.sent;
      pending = null;
      told = d.told || '';
      capped = '';
      noteText = res.words;
      // A not-sent's new id: the files stay in the draft's box.
      files.forEach(function (f) { if (f.chip) drawChip(f); });
      cardState();
    }

    if (card) {
      // The tap that opened the card left where it came from (openCard):
      // this entry keeps it, for Cancel to go back to.
      var st = history.state;
      if (!(st && typeof st.cardFrom === 'string')) {
        var back = cardBack(session(function (s) { return s.getItem(FROM_KEY); }), location.pathname + location.search, Date.now());
        if (back) {
          session(function (s) { s.removeItem(FROM_KEY); });
          history.replaceState(Object.assign({}, st, { cardFrom: back }), '');
        }
      }
      var clipIco = form.querySelector('button.attach'), sendIco = form.querySelector('button.send');
      if (touch && clipIco) touch.setIcon(clipIco, 'attach');
      if (touch && sendIco) touch.setIcon(sendIco, 'send');
      form.querySelector('button.cancel').addEventListener('click', cancel);
      sendIco.addEventListener('click', phoneSend);
      form.addEventListener('input', cardState);
      bodyEl.addEventListener('input', grow);
      document.addEventListener('visibilitychange', function () {
        if (document.visibilityState !== 'visible') {
          if (sendOut) sendOut.hid = true;
          // Hidden is the last sure moment a Home Screen app has: an
          // edit waiting for its save is saved now, not at pagehide.
          if (saveTimer) save();
          return;
        }
        reconcile(); // another page may have settled, sent or changed it meanwhile
      });
      // Another page's write of this draft: a settle, a send, a save.
      window.addEventListener('storage', function (e) { if (e.key === key || e.key === null) reconcile(); });
      cards[key] = {
        busy: function () { return !!sendOut && !sendOut.hid; },
        told: took,
      };
    }

    // cancel is the card's Cancel: at once for a draft empty or unchanged
    // since the card opened, else iOS Mail's sheet.
    function cancel() {
      if (leaving) return;
      var v = current();
      var empty = !pending && !replying && FIELDS.every(function (f) { return !(v[f] || '').trim(); }) && !v.files.length;
      if (empty || !pending && opened && sameFields(v, opened)) {
        if (empty && had) { discard(sheetAt = { base: base, box: box }); return; }
        // Unchanged: nothing to store but an edit still waiting for its
        // save. An untouched reply whose quote came by fetch stores none.
        saveAndLeave(!!saveTimer);
        return;
      }
      // Delete Draft deletes the draft this sheet opened on, or nothing.
      var at = sheetAt = { base: base, box: box };
      touch.sheet({
        label: 'Draft',
        items: touch.draftItems(),
        pick: function (id) {
          if (id === 'delete-draft') discard(at);
          else if (id === 'save-draft') saveAndLeave(!submitting);
        },
      });
    }

    // saveAndLeave leaves the card once its save, if any, has landed.
    function saveAndLeave(saving) {
      clearTimeout(saveTimer);
      saveTimer = 0;
      if (!saving) { leaveCard(''); return; }
      following = false;
      draftLock(function () {
        saveLocked();
        leaveCard('');
      });
    }

    // phoneSend is Send's tap: the draft, pending and all, stored and read
    // back under the drafts lock before the fetch goes out; the answer as
    // JSON. Without Web Locks nothing is sent. What the card showed at the
    // tap, its version and its whole form, is what may go (sendAsk): a
    // draft that moved before the lock is granted isn't sent, and the card
    // shows it and says so, for another tap.
    function phoneSend() {
      if (submitting || pending || leaving || discarded || sendAsk) return;
      if (!hasLocks()) { say(NO_LOCKS); return; }
      clearTimeout(saveTimer);
      saveTimer = 0;
      sendAsk = { base: base, box: box, form: shown() };
      cardState();
      draftLock(sendLocked);
    }
    // shown is the card's whole form as it stands, for comparing.
    function shown() { return JSON.stringify([current(), idEl ? idEl.value : '', idAt, sent]); }
    function sendLocked() {
      var ask = sendAsk;
      sendAsk = null;
      if (submitting || pending || leaving || discarded || !ask) { cardState(); return; }
      if (stamp(storedDraft()) !== ask.base || base !== ask.base || box !== ask.box || shown() !== ask.form) {
        // Another page's write since the tap, taken or not yet: the card
        // shows the stored draft, and nothing goes.
        if (retake()) changed(CHANGED);
        return;
      }
      var block = sentBlock(sent, idAt, Date.now()) || (reading.length ? 'Not sent: an image is still being read.' : sendBlock(live(), sent)) ||
        (recipients() ? '' : 'Not sent: add someone to send it to.');
      // Refused here: the edits the tap's save would have stored are
      // stored now, without pending.
      if (block) { say(block); refused(); return; }
      quoteDead = true; // from the first try on, no quote changes what is sent
      clearTimeout(saveTimer);
      saveTimer = 0;
      var now = Date.now(), prev = { sent: sent, idAt: idAt };
      var v = current();
      v.at = now;
      v.id = idEl ? idEl.value : '';
      v.idAt = sent ? idAt : now;
      v.sent = true;
      v.pending = { id: v.id, at: now };
      delete v.told;
      // A form the server couldn't read would be pending for good: no
      // settle of it could be read either.
      if (formSize(cardFields(key, v)) > MAX_FORM) {
        say('Not sent: this message is too long to send (over ' + sizeText(MAX_FORM) + ' as a form). Shorten it, or send it from the desk.');
        refused();
        return;
      }
      var put = local(function (s) { return persistPending(s, key, base, v); });
      if (put && put.moved) { if (retake()) changed(CHANGED); return; } // another page changed it: nothing sent
      if (!put || !put.ok) {
        say('Not sent: pneu couldn’t save the draft first, so it couldn’t make sure it sends only once. Free some browser storage and try again.');
        refused();
        return;
      }
      adopt(put.draft);
      dirty = false;
      sent = true;
      had = true;
      idAt = v.idAt;
      pending = v.pending;
      told = '';
      noteText = '';
      var ref = { id: v.id, at: now };
      sendOut = { ref: ref, hid: document.visibilityState !== 'visible' };
      sending(true);
      postForm('/send', cardFields(key, v), 0).then(function (r) {
        sendDone(ref, answer(r.status, r.text), prev);
      }, function () {
        sendDone(ref, { state: '' }, prev);
      });
    }

    // refused: Send refused on the card itself, nothing made pending. The
    // tap took the edits waiting for their save off the timer: they are
    // saved now, as the timer would have.
    function refused() {
      if (dirty) saveLocked();
    }

    // sendDone takes the send's answer a, under the drafts lock, if the
    // stored draft is still the one sent. One that doesn't say (no answer,
    // sending, a page that isn't pneu's) is settled.
    function sendDone(ref, a, prev) {
      if (!sendOut || sendOut.ref !== ref) return; // retired: a settle, a discard or a return took over
      draftLock(function () { sendDoneLocked(ref, a, prev); });
    }
    function sendDoneLocked(ref, a, prev) {
      if (!sendOut || sendOut.ref !== ref) return;
      sendOut = null;
      submitting = false;
      if (leaving || discarded) return;
      var cur = storedDraft();
      if (!matches(cur, ref)) { reconcileLocked(); return; } // settled, sent or dropped elsewhere since; a write over it, putDraft refuses
      if (terminal(a.state) || refusal(a)) {
        var res = afterAnswer(cur, a, { now: Date.now(), prev: prev });
        var r = res.draft ? store(function (s) { return putDraft(s, key, base, res.draft); }) : store(function (s) { return removeDraft(s, key, base); });
        if (r && r.ok) {
          if (res.draft) res.draft = r.draft;
          took(a, res);
          return;
        }
        // Not stored, or stored since by another page with this same
        // send pending: settling finds out, as for no answer.
      }
      cardState();
      if (document.visibilityState === 'visible') theSettler().one(key);
    }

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
    function sending(on) {
      submitting = on;
      if (card) { cardState(); return; }
      form.classList.toggle('sending', on);
      sendingToast(on);
      // inert, not disabled: disabled fields would drop out of the POST.
      form.inert = on;
      if (on) form.setAttribute('aria-busy', 'true'); else form.removeAttribute('aria-busy');
    }
    form.addEventListener('submit', function (e) {
      // The phone's native submit (Enter in a field, a keyboard's Go) never
      // sends: Send's tap is the one way in.
      if (card) { e.preventDefault(); return; }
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
      quoteDead = true;
      sent = true;
      had = true;
      idAt = v.idAt;
      arm(false);
      sending(true);
    });
    // A page back from the back-forward cache is editable again, on the
    // draft as stored. Never reload(): a failed send's page is a POST's
    // answer, and would prompt.
    // On the card, a send out when the page was put away is retired: the
    // draft as stored says whether it is pending, and settling finds out.
    // The card takes the stored draft under the drafts lock, behind any
    // save of its own still waiting there, and keeps edits not yet saved
    // over the same draft unsent (mine), as a reconcile does.
    window.addEventListener('pageshow', function (e) {
      if (!e.persisted) return;
      if (!card) {
        sending(false);
        following = true;
        retake();
        return;
      }
      leaving = false;
      retire();
      // Deleted here: it goes, as Cancel would have it go.
      if (discarded) { leaveCard(''); return; }
      sending(false);
      draftLock(function () {
        if (leaving || discarded) return;
        var d = storedDraft();
        if (mine(d)) { keep(d); cardState(); return; }
        retake();
      });
    });
    // The page it came back from saves its last keystrokes as it goes, which
    // can be after this one is back. (The card reconciles on every write.)
    window.addEventListener('storage', function (e) {
      if (!card && e.key === key && following && !submitting) retake();
    });
    // retake puts the stored draft on the page again: false when it was
    // sent or discarded elsewhere, and the page leaves.
    function retake() {
      if (take(true)) { showCc(); return true; }
      submitting = true; // no pagehide save
      form.inert = true;
      if (card) leaving = true;
      location.replace(card ? lastList() : '/');
      return false;
    }

    // ---- keys ----

    // Holding Ctrl (or Cmd) lights Send: Enter now sends. Any other key
    // pressed under it (Ctrl+C, Ctrl+A) is a different chord and unlights it
    // until the modifier is pressed again.
    function arm(on) { form.classList.toggle('armed', on && !submitting && !card); }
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
    function discard(at) {
      if (!card) { deskDiscard(); return; }
      if (leaving || discarded) return;
      clearTimeout(saveTimer);
      saveTimer = 0;
      draftLock(function () { discardLocked(at); });
    }
    function deskDiscard() {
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
      var go = function () {
        if (history.length > 1 && !hadError) history.back();
        else location.replace('/');
      };
      // Beside its thread the draft goes down first (app.js).
      if (Pneu.beside && !hadError) Pneu.beside.close(go); else go();
    }
    // The card's Delete Draft deletes only the version and box at (what
    // the sheet opened on): another page's write since, taken or not yet,
    // is shown, not deleted, and the card says so.
    var NOT_DELETED = 'Not deleted: this draft changed in another window. This is what was saved there.';
    function discardLocked(at) {
      if (leaving || discarded) return;
      var r = at && at.base === base && at.box === box ? store(function (s) { return removeDraft(s, key, base); }) : { moved: true };
      if (r && r.moved) {
        if (retake()) changed(NOT_DELETED);
        return;
      }
      discarded = true;
      retire(); // its answer, whenever it comes, is for nobody
      submitting = true; // no pagehide save
      dropUploads();
      reading = [];
      pending = null; // a settle answering after this changes nothing (matches)
      // As the desk's: the box's files go with it.
      if (outbox()) fetch(outbox() + '/discard', { method: 'POST', credentials: 'same-origin', keepalive: true }).catch(function () {});
      leaveCard('');
    }
    var discardBtn = form.querySelector('button.discard');
    if (discardBtn) discardBtn.addEventListener('click', discard);
    // Esc in a field blurs it (app.js); Esc with nothing focused discards,
    // so a second Esc leaves.
    document.addEventListener('keydown', function (e) {
      if (card || e.key !== 'Escape' || e.defaultPrevented || e.isComposing) return;
      if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
      if (modal()) return;
      // Esc in the thread beside the draft goes back to the draft (app.js).
      if (Pneu.beside && Pneu.beside.reading()) return;
      // The target, not activeElement: app.js has already blurred the field.
      var t = e.target;
      if (t && t.nodeType === 1 && t.closest('input, textarea, select')) return;
      e.preventDefault();
      discard();
    });

    form.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !e.isComposing) {
        e.preventDefault();
        if (submitting || card) return; // the card: only a tap sends
        if (form.requestSubmit) form.requestSubmit(); else form.submit();
        return;
      }
      // Enter in a one-line field would send the message; it never should.
      if (e.key === 'Enter' && !e.defaultPrevented && e.target.nodeName === 'INPUT') e.preventDefault();
    });

    // ---- Cc/Bcc ----

    var toggle = form.querySelector('button.ccbcc-toggle');
    var rows = [form.querySelector('.field.cc'), form.querySelector('.field.bcc')].filter(Boolean);
    // The card's row folds From in too: "Cc/Bcc, From: <address>".
    var fromRow = card ? form.querySelector('.field.from') : null;
    if (fromRow) {
      fromRow.hidden = true;
      rows.push(fromRow);
    }
    function revealCc() {
      rows.forEach(function (r) { r.hidden = false; });
      if (toggle) {
        toggle.hidden = true;
        toggle.setAttribute('aria-expanded', 'true');
      }
    }
    rows.forEach(function (r) {
      var input = r.querySelector('input:not([type=hidden])');
      if (input && !input.value.trim()) r.hidden = true;
    });
    // showCc shows each row that has something in it; the card opens all
    // three when Cc or Bcc has.
    function showCc() {
      var any = false;
      rows.forEach(function (r) {
        var input = r.querySelector('input:not([type=hidden])');
        if (input && input.value.trim()) { r.hidden = false; any = true; }
      });
      if (card && any) { revealCc(); return; }
      if (toggle) toggle.hidden = !rows.some(function (r) { return r.hidden; });
      sumUp();
    }
    // ---- the fields as one line ----
    // A reply under its thread (app.css, stacked) says who it goes to in
    // one line; pressed, it gives way to the fields. They show from the
    // start when there is something to see to in them: no recipient, a
    // subject that was changed, or a send refused.
    var sumEl = form.querySelector('button.sum');
    function openFields() { form.closest('main').classList.add('fields'); }
    function sumUp() {
      if (!sumEl) return;
      if (hadError || !el.to.value.trim() || el.subject.value !== el.subject.defaultValue) openFields();
      var from = form.querySelector('select[name=account]');
      var opt = from && from.options[from.selectedIndex];
      var who = document.createElement('span'), edit = document.createElement('span');
      who.className = 'who';
      edit.className = 'edit';
      edit.textContent = 'edit';
      var me = splitAddress(opt ? opt.textContent : '');
      [['to', namesOf(el.to.value)], ['cc', namesOf(el.cc.value)], ['bcc', namesOf(el.bcc.value)], ['from', me.addr || me.name]].forEach(function (p) {
        if (!p[1]) return;
        var k = document.createElement('span');
        k.className = 'k';
        k.textContent = p[0];
        who.append(k, ' ' + p[1] + ' ');
      });
      sumEl.replaceChildren(who, edit);
    }
    if (sumEl) {
      sumEl.addEventListener('click', function () {
        openFields();
        el.to.focus();
      });
    }
    showCc();
    if (toggle) {
      toggle.addEventListener('click', function () {
        revealCc();
        if (el.cc) el.cc.focus();
      });
    }
    if (fromAddr && fromEl) fromEl.addEventListener('change', showFrom);

    if (card) {
      opened = current();
      grow();
      cardState();
    }

    // ---- caret ----

    if (card) {
      // iOS raises the keyboard only for a tap: the card waits for one.
    } else if (replying) {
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
      if (!f || !f.matches('input, select, main.thread, main.thread *')) bodyEl.focus({ preventScroll: true });
    }

    // ---- the quote of an original shown as HTML ----
    // The page comes with the quote of its text/plain part, if it has one;
    // what was shown takes its place, or it stays if that can't be had.

    // A forward's is the message itself, unquoted, under its header block.

    var quoteFrom = bodyEl.dataset.quoteFrom, forwarding = bodyEl.dataset.forward !== undefined;
    function headEnd(s) { return forwarding ? s.indexOf('\n\n') + 2 : s.indexOf('\n') + 1; }
    if (quoteFrom && !restored && !hadError && !pending) {
      var tail = bodyEl.defaultValue.replace(/^\n+/, ''); // the attribution line and the text part's quote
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
          var shown = htmlToText(doc.body);
          var q = forwarding ? shown && shown + '\n' : quote(shown);
          if (q) afterModal(function () { requote(q); });
        })
        .catch(function (err) { if (!tail.slice(headEnd(tail)).trim()) flash('Could not quote the original: ' + err.message, 'error'); });
    }
    function requote(q) {
      // Restored since, from the cache; or a send has been tried, or ever
      // was: the quote never changes what a draft id was sent with.
      if (restored || submitting || pending || quoteDead || sent || sendAsk) return;
      var v = bodyEl.value, was = current();
      var untouched = card && opened && sameFields(was, opened);
      // Untouched, or typed into above the attribution only.
      if (v !== bodyEl.defaultValue && v.slice(-tail.length) !== tail) return;
      var a = bodyEl.selectionStart, b = bodyEl.selectionEnd, top = bodyEl.scrollTop;
      var at = v.length - tail.length, text = tail.slice(0, headEnd(tail)) + q;
      if (text === tail) return;
      if (touched) edit(at, v.length, text);
      else bodyEl.value = v.slice(0, at) + text;
      bodyEl.setSelectionRange(a, b);
      bodyEl.scrollTop = top;
      // The quote's own insertion doesn't make the card's draft changed.
      if (untouched) opened = current();
      grow();
      // Whatever else made this a draft (a file, a recipient), it was
      // saved without the quote, and a restored one isn't quoted again.
      if (!sameFields(was, server())) saveSoon();
    }

    // ---- files ----

    // outbox is this draft's: the card's box, whatever id it goes under;
    // on the desk, the id's own.
    function outbox() {
      var b = card ? box : boxOf(idEl ? idEl.value : '');
      return b ? '/outbox/' + b : '';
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
      dirty = true;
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
        dirty = true;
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
      var no = submitting || pending || modal();
      e.dataTransfer.dropEffect = no ? 'none' : 'copy';
      var image = Array.prototype.some.call(e.dataTransfer.items, function (i) { return i.kind === 'file' && RASTER.test(i.type); });
      showDrop(no ? '' : image && e.target === bodyEl && !card ? 'text' : 'attach');
    }
    if (listEl) {
      document.addEventListener('dragenter', dragOver);
      document.addEventListener('dragover', dragOver);
      document.addEventListener('dragleave', function (e) { if (!e.relatedTarget) showDrop(''); });
      var drop = function (e) {
        showDrop('');
        if (!carriesFiles(e)) return;
        e.preventDefault();
        if (submitting || pending || modal()) return;
        var items = Array.prototype.filter.call(e.dataTransfer.items, function (i) { return i.kind === 'file'; });
        var list = Array.prototype.filter.call(e.dataTransfer.files, function (file, i) {
          var entry = items[i] && items[i].webkitGetAsEntry && items[i].webkitGetAsEntry();
          if (!entry || !entry.isDirectory) return true;
          flash('Not attached: “' + file.name + '” is a folder.', 'error');
          return false;
        });
        // The phone attaches every file, an image too: no [image: …] line.
        if (e.target === bodyEl && !card) takeIn(list);
        else list.forEach(attach);
      };
      document.addEventListener('drop', drop);
      // A mail frame beside the draft has a document of its own, which
      // would leave a drop to the browser: app.js hands its drags here.
      Pneu.compose.drag = { over: dragOver, drop: drop };
      bodyEl.addEventListener('paste', function (e) {
        var c = e.clipboardData;
        if (!c || !c.files.length || Array.prototype.indexOf.call(c.types, 'text/plain') >= 0) return;
        e.preventDefault();
        if (submitting || pending) return;
        if (card) Array.prototype.slice.call(c.files).forEach(attach);
        else takeIn(Array.prototype.slice.call(c.files));
      });
    }

    // checkHeld asks which of the draft's files the server still has. With
    // no answer the chips stand, and the send finds out. Only the latest
    // ask's answer counts (heldAsk, declared before take's first call),
    // and only for the outbox it asked.
    function checkHeld() {
      var asked = files.filter(function (f) { return f.id; }), url = outbox();
      if (!asked.length || !url) return;
      var n = ++heldAsk;
      fetch(url, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
        .then(function (res) { return res.ok ? res.json() : null; })
        .then(function (v) {
          if (n !== heldAsk || url !== outbox() || !v || !Array.isArray(v.ids)) return;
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
        var untouched = f.from && card && opened && sameFields(current(), opened);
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
          f.why = other ? 'the server didn’t take it as this image' :
            f.from && status === 404 ? 'it’s no longer in the mail' : uploadError(status, xhr.responseText);
        }
        // A forward's own file, come for a page with no draft, makes none.
        if (untouched) opened = current();
        drawChip(f);
        if (!f.from || had) {
          dirty = true;
          save();
        }
        pump();
      }
      xhr.upload.addEventListener('progress', function (e) {
        if (!upload || upload.xhr !== xhr || !e.lengthComputable || !e.total) return;
        f.part = e.loaded / e.total;
        drawChip(f);
      });
      xhr.addEventListener('load', function () { done(xhr.status); });
      xhr.addEventListener('error', function () { done(0); });
      if (f.from) { // the server has it: it copies it here
        xhr.open('POST', outbox() + f.from);
        xhr.send();
        return;
      }
      xhr.open('POST', outbox() + '?name=' + encodeURIComponent(f.name));
      xhr.send(f.file); // its type goes as the Content-Type
    }

    // A forward's files, on a page with no draft of it. They are the
    // server's as its fields are: alone they make no draft. None is refused
    // here, or one would be missing without a word: Send says what is too much.
    if (forwarding && !had && !hadError) {
      JSON.parse(bodyEl.dataset.forward).forEach(function (f) {
        addFile({ name: f.name, type: f.type, size: f.size, inline: false, state: 'up', from: f.from });
      });
      serverFiles = files.slice();
      if (card) opened = current();
      showChips();
      pump();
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
      dirty = true;
      save();
      pump();
      if (card) cardState(); // the last upload gone: Send may go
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
        c.li.insertBefore(c.img, c.li.firstChild);
      }
      // By the draft's outbox as it is now: a settle's new id has the files.
      var src = thumb ? outbox() + '/' + f.id : '';
      if (thumb && c.img.getAttribute('src') !== src) {
        c.img.hidden = false;
        c.img.src = src;
      } else if (!thumb && c.img) c.img.hidden = true;
      if (card) cardState();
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
          if (card) {
            // A row: the name over the address, taken by a tap.
            var who = splitAddress(s);
            [['nm', who.name], ['ad', who.addr]].forEach(function (x) {
              if (!x[1]) return;
              var sp = document.createElement('span');
              sp.className = x[0];
              sp.textContent = x[1];
              li.appendChild(sp);
            });
            li.addEventListener('click', function () { choose(options.indexOf(o)); });
          } else li.textContent = s;
          li.addEventListener('mousedown', function (e) { e.preventDefault(); if (!card) choose(options.indexOf(o)); });
          var o = { li: li, value: s };
          options.push(o);
          list.appendChild(li);
        });
        if (!options.length) { close(); return; }
        list.hidden = false;
        input.setAttribute('aria-expanded', 'true');
        if (!card) setActive(0);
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
