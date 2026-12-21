// attn.js — correcting attention (docs/attention.md "Correction",
// docs/inbox.md 4): m opens a chooser for the cursor thread (list) or the
// open thread that leads with the sender. It asks the server at once what a
// rule would bind (the preview), and draws that, the mail claiming the
// sender, the four levels (1–4; the current one marked with who decided)
// and the scope: this sender (or list), always, or just this thread (s
// flips it). A level acts at once in the scope shown: the rule from the
// preview's token, or the thread's own correction (app.js POSTs either,
// the dialog is gone by then). A rule is offered only once its binding is
// drawn; until the preview answers, a level acts only when the user has
// picked the thread. The dialog follows docs/actions.md: showModal, armed
// only once drawn and the key that opened it is up, repeats ignored, every
// key its own, and the key that confirms is swallowed through its keyup
// (hold). Everything from the server goes in through textContent.
//
// The pure half decides what the chooser offers (chooser, scopeOf), the
// keys that pick it (keymap) and the held key (Hold); the dialog only draws
// and dispatches what they return. It runs under node (web/attn.test.js);
// the DOM half needs dialog.js (Arming, dialogKey, field), and on the
// phone touch.js (icon).
(function (root) {
  'use strict';

  var own = Object.prototype.hasOwnProperty;

  var LEVELS = ['now', 'today', 'later', 'never'];
  // A level as the user reads it: never is stored as never, and read as
  // the list it puts mail on.
  var NAMES = { now: 'Now', today: 'Today', later: 'Later', never: 'Noise' };
  // Where a thread at each level shows (docs/attention.md "Threads and lists").
  var WHERE = { now: 'Inbox, counted on the bar', today: 'Inbox', later: 'the Later list', never: 'the Noise list' };
  // Who decided (correct.go's words).
  var BY = { user: 'you', rule: 'your rule', model: 'the model', auto: 'pneu', none: '' };
  // The lists cut from the inbox, and the levels each shows.
  var VIEW_LEVELS = { inbox: ['now', 'today'], later: ['later'], noise: ['never'] };
  // tag.go's maxTagIDs: the most ids one correction takes.
  var MAX_IDS = 500;

  function level(s) { return typeof s === 'string' && own.call(NAMES, s) ? s : null; }
  function by(s) { return typeof s === 'string' && own.call(BY, s) ? s : 'none'; }

  // mark is a thread's attention as the thread page and the chooser say
  // it: "later · by you", "today · not judged yet", "noise · by pneu".
  function mark(l, b) {
    l = level(l);
    if (!l) return '';
    b = by(b);
    return NAMES[l].toLowerCase() + ' · ' + (b === 'none' ? 'not judged yet' : 'by ' + BY[b]);
  }

  // sorted says view is one of the lists attention cuts; leaves, that a
  // row at l doesn't belong on it.
  function sorted(view) { return typeof view === 'string' && own.call(VIEW_LEVELS, view); }
  function leaves(view, l) { return sorted(view) && VIEW_LEVELS[view].indexOf(l) < 0; }

  function splitIds(ids) { return String(ids == null ? '' : ids).trim().split(/\s+/).filter(Boolean); }

  function decode(s) {
    try { return decodeURIComponent(String(s).replace(/\+/g, ' ')); } catch (e) { return String(s); }
  }

  // senderOf is the message whose sender the chooser previews on a thread:
  // the one m was typed in (its frame), else the cursor message, if it is
  // one of the thread's inbox messages (ids, as data-attn-ids carries
  // them); else the newest of those. Raw ids in, a raw id (or '') out.
  function senderOf(ids, framed, cursor) {
    var list = splitIds(ids).map(decode);
    if (framed != null && list.indexOf(framed) >= 0) return framed;
    if (cursor != null && list.indexOf(cursor) >= 0) return cursor;
    return list.length ? list[list.length - 1] : '';
  }

  // ---- the chooser ---------------------------------------------------------
  // ident is {ids, msgid, level, by}; state is what the open has learned:
  // {loading (the preview asked, not answered), preview (preview()'s, with
  // a token), noSender, error (text), scope (the user's pick, 'always' or
  // 'thread', or none)}.

  function ruleOffered(st) { return !!(st && st.preview && st.preview.token); }
  function threadOffered(ident) { var n = splitIds(ident.ids).length; return n > 0 && n <= MAX_IDS; }

  // scopeDefault is the scope a drawn preview starts in: always only for a
  // binding that is verified (the address, or a list its signature
  // covers) and not GitHub's, whose rule would bind a repository's people
  // and bots alike.
  function scopeDefault(p) { return p && p.token && p.verified && !p.github ? 'always' : 'thread'; }

  // scopeOf is the scope a level acts in now: 'always', 'thread', or ''
  // while none can (the preview not yet drawn and the thread not picked,
  // or neither offered). Always only with a drawn preview's token. A
  // thread too large to set is never a reason to start at always: where
  // the default would be the thread, nothing acts until the user picks
  // always.
  function scopeOf(ident, st) {
    st = st || {};
    var rule = ruleOffered(st), thread = threadOffered(ident);
    var want = st.scope || (rule ? scopeDefault(st.preview) : st.loading ? '' : 'thread');
    if (want === 'always' && rule) return 'always';
    if (want === 'thread' && thread) return 'thread';
    if (thread && !rule && !st.loading) return 'thread';
    return '';
  }

  // flip is the scope s moves to, or null for none: the other one, or,
  // with none yet, the thread, else always.
  function flip(ident, st) {
    var now = scopeOf(ident, st);
    if (now === 'always' && threadOffered(ident)) return 'thread';
    if (now === 'thread' && ruleOffered(st)) return 'always';
    if (now === '' && threadOffered(ident)) return 'thread';
    if (now === '' && ruleOffered(st)) return 'always';
    return null;
  }

  // nowLines is what Now does under a rule from p, two things apart: this
  // message, and the later mail the rule matches (decide.go). A list
  // nothing signed comes first: nothing on it is ever raised, a bot's or
  // a person's. capped is the server's word that this message held.
  function nowLines(p, capped) {
    if (p.list && !raises(p)) return ['Nothing on this list can reach Now', 'this message stays at Today'];
    if (p.bot) {
      return ['This message: Today, a GitHub bot never interrupts',
        'later mail: this bot’s notices stay at Today; ' + (p.list ? 'the list’s' : 'this address’s') + ' verified mail from people goes to Now'];
    }
    var here = raises(p) && !capped ? 'This message: Now' : 'This message: Today (not verified)';
    return [here, 'later mail: Now when ' + (p.list ? 'from and signed by' : 'signed by') + ' the sender’s domain, else Today'];
  }

  function nowWhere(p, capped) { return nowLines(p, capped).join('; ') + '.'; }

  // chooser is what the dialog draws for ident in state st: {title,
  // binding, recent, loading, now (what Now does under always, or ''),
  // choices (the levels), scopes, scope, notes}. A choice is {key, act:
  // 'pick', level, label, where, lines, cur, who, off}; a scope {act:
  // 'scope', to, label, on, off}.
  function chooser(ident, st) {
    st = st || {};
    var p = ruleOffered(st) ? st.preview : null;
    var scope = scopeOf(ident, st);
    var thread = threadOffered(ident);
    var n = splitIds(ident.ids).length;
    var cur = level(ident.level);
    var notes = [];
    var choices = [];
    var label = p && p.list ? 'This list, always' : 'This sender, always';
    if (thread || p || st.loading) {
      LEVELS.forEach(function (l, i) {
        var c = { key: String(i + 1), act: 'pick', level: l, label: NAMES[l], where: WHERE[l], off: !scope };
        // Under always, Now's row says this message's part; the line
        // under the scope says both (now).
        if (scope === 'always' && l === 'now') { c.lines = nowLines(p); c.where = c.lines[0]; }
        if (l === cur) {
          var b = by(ident.by);
          c.cur = true;
          c.who = b === 'none' ? 'not judged yet' : 'set by ' + BY[b];
        }
        choices.push(c);
      });
    }
    var scopes = [];
    if (p || st.loading) {
      scopes.push({ act: 'scope', to: 'always', label: label, on: scope === 'always', off: !p });
    }
    if (scopes.length || thread) scopes.push({ act: 'scope', to: 'thread', label: 'Just this thread', on: scope === 'thread', off: !thread });
    if (n > MAX_IDS) {
      notes.push({ parts: ['This thread has ' + n + ' messages in the inbox, more than ' + MAX_IDS + ' can be set at once: it can’t be set as one.' +
        (p && !scope ? ' To make a rule instead, pick “' + label + '”.' : '')], bad: true });
    }
    if (st.noSender) {
      notes.push({ parts: ['No single sender to make a rule for: the message has more than one From, or copies of it disagree.' + (thread ? ' Only this thread can be set.' : '')], bad: true });
    }
    if (st.error) notes.push({ parts: ['Couldn’t read the sender: ', V(st.error, 300), thread ? '. Only this thread can be set.' : ''], bad: true });
    if (scope === 'always' && p.current && p.current.by === 'user') notes.push({ parts: ['Your own choice on this message stays; the rule decides the rest.'] });
    var bind = null;
    if (p) {
      var v = verification(p);
      bind = { matches: binding(p), sender: v.line, note: v.note, bad: !p.verified };
    }
    return {
      title: 'Attention', binding: bind, recent: p && p.recent ? p.recent : null, loading: !!st.loading, now: scope === 'always' ? nowWhere(p) : '',
      choices: choices, scopes: scopes, scope: scope, flip: flip(ident, st), notes: notes,
    };
  }

  // keymap is a phase's keys: each level's while it can act, s while there
  // is a scope to flip to, and Escape and q to close.
  function keymap(phase) {
    var m = { Escape: { act: 'close' }, q: { act: 'close' } };
    (phase.choices || []).forEach(function (c) { if (!c.off) m[c.key] = c; });
    if (phase.flip) m.s = { act: 'scope', to: phase.flip };
    return m;
  }

  // closes says acting on c ends the dialog (its key is then held).
  function closes(c) { return !!c && (c.act === 'pick' || c.act === 'close'); }

  // Hold swallows the key that confirmed, repeats and all, until its keyup:
  // the dialog has closed on the keydown, and a held 3 must not go on to
  // be the view key 3 while its write is in flight.
  function Hold() { this.code = ''; this.key = ''; this.on = false; }
  Hold.prototype.start = function (e) {
    if (!e) return;
    this.code = e.code || '';
    this.key = String(e.key || '');
    this.on = true;
  };
  Hold.prototype.match = function (e) {
    return this.on && !!e && (this.code ? e.code === this.code : String(e.key).toLowerCase() === this.key.toLowerCase());
  };
  // keydown: whether e is the held key (to be dropped).
  Hold.prototype.keydown = function (e) { return this.match(e); };
  Hold.prototype.keyup = function (e) { if (this.match(e)) this.on = false; };
  Hold.prototype.clear = function () { this.on = false; };

  // ---- the sender ----------------------------------------------------------

  var TOKEN = /^[0-9a-f]{32}$/;
  var CAP = { from: 320, list: 255, domain: 253, subject: 200, date: 16 };
  // correct.go's recent mail: attention.RecentMax.
  var RECENT = 5;

  function bounded(v, n) { return typeof v === 'string' && Array.from(v).length <= n ? v : null; }

  // A line the chooser draws is parts: the page's own words as strings, and
  // each value the sender wrote as V, its own untrusted field, bounded by
  // itself, never by the line it sits in. plain is a line's text.
  function V(v, cap) { return { v: String(v == null ? '' : v), cap: cap }; }
  function plain(parts) { return (parts || []).map(function (x) { return typeof x === 'string' ? x : x.v; }).join(''); }

  // recentOf checks the preview's recent mail: null (none shown) unless it
  // is at most RECENT {subject, date}, each bounded. The sender's text,
  // drawn only as text.
  function recentOf(r) {
    if (!Array.isArray(r) || r.length > RECENT) return null;
    var out = [];
    for (var i = 0; i < r.length; i++) {
      var m = r[i];
      if (!m || typeof m !== 'object') return null;
      var subject = bounded(m.subject, CAP.subject), date = bounded(m.date, CAP.date);
      if (subject === null || date === null) return null;
      out.push({ subject: subject, date: date });
    }
    return out;
  }

  // preview checks GET /attention/{account}/{msgid}'s answer and returns
  // it as {current: {level, by} | null, from, list, domain, verified,
  // github, bot, token, recent, noSender}, or null when it isn't one. A
  // rule needs a token and exactly one of from or list; anything else
  // offers none. Recent mail that isn't what it should be is none, never
  // a refused preview.
  function preview(d) {
    if (!d || typeof d !== 'object') return null;
    var out = {
      current: null, from: '', list: '', domain: '', verified: d.verified === true, github: d.github === true, bot: d.bot === true,
      token: '', recent: null, noSender: false,
    };
    if (d.current != null) {
      var l = d.current && level(d.current.attention);
      if (!l) return null;
      out.current = { level: l, by: by(d.current.by) };
    }
    if (d.reason === 'no-sender') { out.noSender = true; return out; }
    if (d.reason != null) return null;
    var from = d.from == null ? '' : bounded(d.from, CAP.from);
    var list = d.list == null ? '' : bounded(d.list, CAP.list);
    var domain = d.domain == null ? '' : bounded(d.domain, CAP.domain);
    if (from === null || list === null || domain === null || !(from === '') === !(list === '') || (from && domain)) return null;
    if (typeof d.token !== 'string' || !TOKEN.test(d.token)) return null;
    out.from = from; out.list = list; out.domain = domain; out.token = d.token;
    out.recent = recentOf(d.recent);
    return out;
  }

  function domainOf(addr) {
    var i = String(addr).lastIndexOf('@');
    return i < 0 ? '' : String(addr).slice(i + 1);
  }

  // raises says a rule from p at Now puts this message at Now (decide.go):
  // it is verified, for a list by the signing domain the rule records.
  function raises(p) { return p.verified && (p.from ? true : !!p.domain); }

  // binding is what a rule from p matches, in full: every message from
  // the address that names no list, or every message carrying the list's
  // id, signed or not (decide.go matchRule).
  function binding(p) {
    if (p.from) return ['mail from ', V(p.from, CAP.from), ' that names no list, signed or not'];
    return ['mail on the list ', V(p.list, CAP.list), ', signed or not'];
  }

  // verification says whether this message's sender is verified, and what
  // can be raised to Now: quieter levels apply to everything the rule
  // matches; Now only to mail signed by the domain, and never when this
  // message wasn't (docs/attention.md A4). The domain is named once a line.
  function verification(p) {
    var d = V(p.from ? domainOf(p.from) : p.domain, CAP.domain);
    if (p.from && p.verified) {
      return {
        line: ['this message is signed by ', d, ' (verified)'],
        note: ['Quieter levels apply to all of it. Only mail signed by ', d, ' can be raised to Now; the rest from this address gets no more than Today.'],
      };
    }
    if (p.from) {
      return {
        line: ['this message isn’t signed by ', d, ' (not verified)'],
        note: ['Not verified: Now holds this message at Today. Quieter levels apply to all mail from this address; only its mail signed by ', d, ' can reach Now.'],
      };
    }
    if (p.verified && p.domain) {
      return {
        line: ['this message is from and signed by ', d, ' (verified)'],
        note: ['Quieter levels apply to the whole list. Only its mail from and signed by ', d, ' can be raised to Now; the rest gets no more than Today.'],
      };
    }
    return {
      line: ['no signature by the sender covers the list (not verified)'],
      note: ['Not verified: a rule can make this list quieter, but nothing on it can be raised to Now.'],
    };
  }

  // ---- words for the status line -------------------------------------------

  // doneText says which was made: a rule, or this thread's correction.
  // It names no sender: the line is plain text, and the chooser showed the
  // binding.
  function doneText(resp, p) {
    var l = level(resp && resp.level);
    var where = WHERE[l] || '';
    if (resp && resp.action === 'rule') {
      var what = (p && p.list ? 'Mail on this list goes to ' : 'Mail from this sender goes to ') + where;
      return l === 'now' && p ? what + '. ' + nowWhere(p, resp.capped === true) : what;
    }
    return 'This thread goes to ' + where;
  }

  function undoText(action, resp) {
    resp = resp || {};
    if (action === 'rule') return resp.ruleKept ? 'The rule changed since; left as it is' : 'Undid the rule';
    var kept = resp.kept > 0 ? resp.kept : 0;
    var back = Array.isArray(resp.ids) ? resp.ids.length : 0;
    if (kept && !back) return 'Changed since; left as it is';
    if (kept) return 'Undid the attention change · ' + kept + (kept === 1 ? ' message' : ' messages') + ' changed since kept';
    return 'Undid the attention change';
  }

  // body is POST /attention's form: ids as the page carries them.
  function body(account, ids, l) {
    var p = new URLSearchParams();
    p.set('account', account);
    p.set('ids', splitIds(ids).join(' '));
    p.set('level', l);
    return p.toString();
  }

  // previewURL is the GET for msgid (url.PathEscape'd, as data-msgid and
  // data-attn-msg carry it).
  function previewURL(account, msgid) {
    return '/attention/' + encodeURIComponent(account) + '/' + msgid;
  }

  var A = {
    LEVELS: LEVELS, NAMES: NAMES, WHERE: WHERE, MAX_IDS: MAX_IDS, level: level, by: by, mark: mark, leaves: leaves, sorted: sorted,
    senderOf: senderOf, chooser: chooser, scopeOf: scopeOf, scopeDefault: scopeDefault, keymap: keymap, closes: closes, Hold: Hold, preview: preview,
    raises: raises, binding: binding, verification: verification, nowLines: nowLines, plain: plain, doneText: doneText, undoText: undoText, body: body,
    previewURL: previewURL, splitIds: splitIds,
  };
  if (typeof module === 'object' && module.exports) {
    module.exports = A;
    return;
  }
  var Pneu = (root.Pneu = root.Pneu || {});
  Pneu.attn = A;

  // ---- the dialog ------------------------------------------------------------
  // One at a time, bound when m is pressed to ident: {kind: 'list' |
  // 'thread', el (the row or the thread), article (the message whose sender
  // is previewed, on a thread), account, ids (the ids to set), msgid (that
  // message's, url.PathEscape'd), level, by, subject}. ctx (app.js):
  //   live(ident)                ident is still what the page shows
  //   set(ident, level)          the thread's correction; the dialog is closed
  //   rule(ident, preview, lvl)  the rule from the preview's token; closed
  //   flash(text, kind)          the status line
  //   linkText(outcome)          a client's words for an unreached server
  //   onClose()                  the dialog has gone

  var C = null;
  var hold = new Hold();
  var X = function () { return root.Pneu.dialog; };
  function phone() { return !!document.body && document.body.hasAttribute('data-phone'); }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // open draws the chooser and asks for the preview: every open its own,
  // and its own token.
  function open(ident, e, ctx) {
    if (C || !ident || (e && e.repeat) || !X()) return;
    var c = C = { ident: ident, ctx: ctx, arm: null, dlg: null, fns: {}, abort: null, state: {}, phase: null };
    c.arm = new (X().Arming)(e ? { code: e.code, key: e.key } : null);
    c.onBlur = function () { if (C === c && !c.arm.armed()) cancel(); };
    window.addEventListener('blur', c.onBlur);
    if (ident.msgid) c.state.loading = true;
    draw();
    if (ident.msgid) askPreview(c);
  }

  function cancel() {
    if (!C) return;
    var c = C;
    C = null;
    if (c.abort) c.abort.abort();
    window.removeEventListener('blur', c.onBlur);
    if (c.dlg) {
      if (c.dlg.open) c.dlg.close();
      c.dlg.remove();
    }
    if (c.ctx.onClose) c.ctx.onClose();
  }

  // cancelFor drops a chooser bound to node or to something inside it: a
  // list or thread re-rendered or removed, a message's frame replaced.
  function cancelFor(node) {
    if (!C || !node) return;
    var id = C.ident;
    if (id.el === node || node.contains(id.el) || (id.article && (id.article === node || node.contains(id.article)))) cancel();
  }

  // swallow takes a keydown before the app's map does (app.js asks first):
  // the held confirming key, repeats included.
  function swallow(e) {
    if (!hold.keydown(e)) return false;
    e.preventDefault();
    if (e.stopPropagation) e.stopPropagation();
    return true;
  }

  function keyup(e) {
    hold.keyup(e);
    if (C && C.arm) C.arm.keyup(e);
  }

  window.addEventListener('blur', function () { hold.clear(); });

  // act runs choice ch, picked by key event e (null for a click). A level
  // acts in the scope drawn, and only while that scope can.
  function act(c, ch, e) {
    if (C !== c) return;
    if (ch.act === 'scope') {
      if (!ch.to || ch.to === c.phase.scope) return;
      if (ch.to === 'always' ? !ruleOffered(c.state) : !threadOffered(c.ident)) return;
      c.state.scope = ch.to;
      draw(e || null);
      return;
    }
    var scope = c.phase.scope;
    if (ch.act === 'pick' && (ch.off || !scope)) return;
    if (closes(ch) && e) hold.start(e);
    if (ch.act === 'close') { cancel(); return; }
    var ident = c.ident, ctx = c.ctx, p = c.state.preview;
    cancel();
    if (ctx.live && !ctx.live(ident)) { ctx.flash('That thread is no longer open: nothing was changed'); return; }
    if (scope === 'always') ctx.rule(ident, p, ch.level);
    else ctx.set(ident, ch.level);
  }

  function ensureDialog() {
    var c = C;
    if (c.dlg) return c.dlg;
    var d = el('dialog');
    d.id = 'attn';
    d.tabIndex = -1;
    d.setAttribute('aria-label', 'Attention');
    d.addEventListener('keydown', function (e) {
      e.stopPropagation();
      c.downArmed = false;
      var t = e.target && e.target.closest ? e.target : null;
      var btn = t && t.closest('button');
      var what = C === c ? X().dialogKey(e, c.arm.armed(), c.fns, btn ? 'button' : 'other') : 'drop';
      if (what === 'native') return;
      e.preventDefault();
      if (what === 'act') c.fns[e.key](e);
      else if (what === 'press' && typeof btn.pneuAct === 'function') btn.pneuAct(e);
    });
    d.addEventListener('keyup', function (e) {
      e.stopPropagation();
      if ((e.key === ' ' || e.key === 'Enter') && e.target && e.target.closest && e.target.closest('button')) e.preventDefault();
      keyup(e);
    });
    d.addEventListener('cancel', function (e) { e.preventDefault(); });
    d.addEventListener('pointerdown', function () { c.downArmed = C === c && c.arm.armed(); }, true);
    d.addEventListener('click', function (e) { if (e.target === d && c.downArmed) cancel(); });
    d.addEventListener('close', function () { if (C === c) cancel(); });
    c.dlg = d;
    document.body.appendChild(d);
    return d;
  }

  // button is one choice: it acts on a click only while armed, and only
  // when the pointer went down while armed or the click came with no
  // pointer at all (a screen reader's, detail 0), as touch.js armed's do;
  // on Enter/Space only armed. k names it, to keep focus on it through a
  // redraw. On the phone it is in the tab order.
  function button(c, ch, kids, k) {
    var b = el('button');
    b.type = 'button';
    b.tabIndex = phone() ? 0 : -1;
    b.dataset.k = k;
    kids.forEach(function (x) { if (x) b.appendChild(x); });
    b.addEventListener('click', function (e) {
      e.stopPropagation();
      var ok = C === c && c.arm.armed() && (c.downArmed || e.detail === 0);
      c.downArmed = false;
      if (ok) act(c, ch, null);
    });
    b.pneuAct = function (e) { if (C === c && c.arm.armed()) act(c, ch, e); };
    return b;
  }

  // rearm: a key (or an answer arriving, null) moved the dialog on; what it
  // shows now arms once drawn and that key is up. A key the previous
  // arming still waited on stays required.
  function rearm(c, trigger) {
    var prev = c.arm;
    var a = new (X().Arming)(trigger ? { code: trigger.code, key: trigger.key } : null);
    if (!trigger && prev && !prev.released) { a.code = prev.code; a.key = prev.key; a.released = false; }
    c.arm = a;
  }

  function subjectLine(c) {
    var p = el('p', 'subject');
    p.appendChild(X().field(c.ident.subject || '(no subject)', { cap: 200 }));
    return p;
  }

  // line draws parts into a new element: the page's words as text, each
  // sender value its own untrusted field.
  function line(tag, cls, parts) {
    var e = el(tag, cls);
    parts.forEach(function (x) {
      if (typeof x === 'string') { if (x) e.appendChild(document.createTextNode(x)); }
      else e.appendChild(X().field(x.v, { cap: x.cap }));
    });
    return e;
  }

  // levelIcon is the phone's icon for level l, from the one set; null on
  // the desk, whose chooser is words and keys.
  function levelIcon(l) {
    var T = root.Pneu.touch;
    if (!phone() || !T || !T.icon) return null;
    var i = T.icon(T.levelIcon(l));
    if (i) i.setAttribute('aria-hidden', 'true');
    return i;
  }

  // draw replaces the dialog's content with the chooser for C's state, its
  // keys keymap's. trigger: the key or answer that moved it on (undefined
  // for the first draw: the opening key's arming stands). What varies in
  // length (the binding, its note, the recent mail) scrolls in its own
  // region; the levels and the scope are its fixed foot, so the scope a
  // level acts in is in view whenever a level is.
  function draw(trigger) {
    var c = C;
    var d = ensureDialog();
    if (trigger !== undefined) rearm(c, trigger);
    c.downArmed = false;
    var focused = d.contains(document.activeElement) && document.activeElement.dataset ? document.activeElement.dataset.k : '';
    var phase = c.phase = chooser(c.ident, c.state);
    var top = el('div', 'about');
    top.tabIndex = 0;
    [el('h2', null, phase.title), subjectLine(c)].forEach(function (x) { top.appendChild(x); });
    // What a rule would bind, before any level that could make it.
    if (phase.binding) {
      var b = el('div', 'binding');
      var dest = el('p', 'dest');
      dest.appendChild(el('span', 'label', 'Matches'));
      dest.appendChild(line('span', 'what', phase.binding.matches));
      b.appendChild(dest);
      b.appendChild(line('p', 'signed', phase.binding.sender));
      b.appendChild(line('p', 'note' + (phase.binding.bad ? ' bad' : ''), phase.binding.note));
      top.appendChild(b);
    } else if (phase.loading) {
      top.appendChild(el('p', 'note reading', 'Reading the sender…'));
    }
    if (phase.recent) {
      var r = el('section', 'recent');
      r.appendChild(el('p', 'label', 'Mail claiming this sender, last 30 days'));
      if (!phase.recent.length) r.appendChild(el('p', 'note', 'None'));
      else {
        var ol = el('ol');
        phase.recent.forEach(function (m) {
          var li = el('li');
          li.appendChild(X().field(m.subject || '(no subject)', { cap: CAP.subject }));
          li.appendChild(X().field(m.date, { cap: CAP.date, cls: 'date' }));
          ol.appendChild(li);
        });
        r.appendChild(ol);
      }
      top.appendChild(r);
    }
    var kids = [];
    var map = keymap(phase);
    c.fns = {};
    Object.keys(map).forEach(function (k) { c.fns[k] = function (e) { act(c, map[k], e); }; });
    if (phase.choices.length) {
      var lv = el('ol', 'levels');
      phase.choices.forEach(function (ch) {
        var li = el('li', [ch.cur ? 'cur' : '', ch.off ? 'off' : ''].join(' ').trim());
        var where = el('span', 'where', ch.where || '');
        if (ch.who) where.appendChild(el('span', 'who', ' · ' + ch.who));
        var btn = button(c, ch, [levelIcon(ch.level), el('kbd', '', ch.key), el('span', 'name', ch.label), where], 'level-' + ch.level);
        if (ch.off) btn.setAttribute('aria-disabled', 'true');
        if (ch.cur) btn.setAttribute('aria-current', 'true');
        li.appendChild(btn);
        lv.appendChild(li);
      });
      kids.push(lv);
    }
    if (phase.scopes.length) {
      var sc = el('div', 'scope');
      sc.setAttribute('role', 'group');
      sc.setAttribute('aria-label', 'Scope');
      if (phase.flip) sc.appendChild(el('kbd', '', 's'));
      phase.scopes.forEach(function (ch) {
        var btn = button(c, ch, [el('span', 'name', ch.label)], 'scope-' + ch.to);
        btn.setAttribute('aria-pressed', ch.on ? 'true' : 'false');
        if (ch.off) btn.setAttribute('aria-disabled', 'true');
        if (ch.on) btn.className = 'on';
        sc.appendChild(btn);
      });
      kids.push(sc);
    }
    if (phase.now && phase.choices.length) kids.push(el('p', 'note nowline', 'Now: ' + phase.now));
    if (phase.notes.length) {
      var notes = el('div', 'notes');
      phase.notes.forEach(function (n) { notes.appendChild(line('p', 'note' + (n.bad ? ' bad' : ''), n.parts)); });
      kids.push(notes);
    }
    var bar = el('div', 'actions');
    bar.appendChild(button(c, { act: 'close' }, [el('kbd', '', 'Esc'), el('span', 'name', 'Close')], 'close'));
    kids.push(bar);
    var foot = el('div', 'foot');
    kids.forEach(function (x) { foot.appendChild(x); });
    d.replaceChildren(top, foot);
    if (!d.open) d.showModal();
    var again = focused && d.querySelector('button[data-k="' + focused + '"]');
    (again || d).focus({ preventScroll: true });
    var arm = c.arm;
    requestAnimationFrame(function () { requestAnimationFrame(function () { arm.rendered(); }); });
  }

  // askPreview asks what a rule would bind, whether the sender is
  // verified, and the mail claiming the sender. A failure, a refusal or no
  // single sender leaves this thread alone to set.
  function askPreview(c) {
    c.abort = new AbortController();
    fetch(previewURL(c.ident.account, c.ident.msgid), {
      credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' }, signal: c.abort.signal,
    }).then(function (res) {
      return res.json().catch(function () { return null; }).then(function (data) {
        if (!res.ok) {
          var L = root.Pneu.link;
          var out = L ? L.outcome(res.headers, data) : '';
          var lt = out && c.ctx.linkText ? c.ctx.linkText(out) : '';
          throw new Error(lt || (data && typeof data.error === 'string' ? data.error : 'HTTP ' + res.status));
        }
        var p = preview(data);
        if (!p) throw new Error('the server’s answer wasn’t one pneu reads');
        return p;
      });
    }).then(function (p) {
      if (C !== c) return;
      c.abort = null;
      c.state.loading = false;
      if (p.noSender) c.state.noSender = true;
      else c.state.preview = p;
      draw(null);
    }).catch(function (err) {
      if (C !== c || (c.abort && c.abort.signal.aborted)) return;
      c.abort = null;
      c.state.loading = false;
      c.state.error = err && err.message || 'network error';
      draw(null);
    });
  }

  A.open = open;
  A.cancel = cancel;
  A.cancelFor = cancelFor;
  A.swallow = swallow;
  A.keyup = keyup;
  A.active = function () { return !!C; };
})(this);
