// attn.js — correcting attention (docs/attention.md "Correction"): m opens
// a chooser for the cursor thread (list) or the open thread, the four
// levels on 1–4, the current one marked with who decided it. Choosing one
// is the thread's own correction (app.js POSTs it, the dialog is gone by
// then). s asks the server what a rule for the sender would match and
// shows it, with whether the sender is verified, before anything is saved;
// 1–4 there make the rule from that preview's token. The dialog follows
// docs/actions.md: showModal, armed only once drawn and the key that
// opened it is up, repeats ignored, every key its own, and the key that
// confirms is swallowed through its keyup (hold). Everything from the
// server goes in through textContent.
//
// The pure half decides what each phase offers (chooser, sender), the keys
// that pick it (keymap) and the held key (Hold); the dialog only draws and
// dispatches what they return. It runs under node (web/attn.test.js); the
// DOM half needs actions.js (Arming, dialogKey, field).
(function (root) {
  'use strict';

  var own = Object.prototype.hasOwnProperty;

  var LEVELS = ['now', 'today', 'later', 'never'];
  var NAMES = { now: 'Now', today: 'Today', later: 'Later', never: 'Never' };
  // Where a thread at each level shows (docs/attention.md "Threads and lists").
  var WHERE = { now: 'Inbox, counted on the bar', today: 'Inbox', later: 'the Later list', never: 'Noise' };
  // Who decided (correct.go's words).
  var BY = { user: 'you', rule: 'your rule', model: 'the model', auto: 'pneu', none: '' };
  // The lists cut from the inbox, and the levels each shows.
  var VIEW_LEVELS = { inbox: ['now', 'today'], later: ['later'], noise: ['never'] };
  // tag.go's maxTagIDs: the most ids one correction takes.
  var MAX_IDS = 500;

  function level(s) { return typeof s === 'string' && own.call(NAMES, s) ? s : null; }
  function by(s) { return typeof s === 'string' && own.call(BY, s) ? s : 'none'; }

  // mark is a thread's attention as the thread page and the chooser say
  // it: "later · by you", "today · not judged yet".
  function mark(l, b) {
    l = level(l);
    if (!l) return '';
    b = by(b);
    return l + ' · ' + (b === 'none' ? 'not judged yet' : 'by ' + BY[b]);
  }

  // sorted says view is one of the lists attention cuts; leaves, that a
  // row at l doesn't belong on it.
  function sorted(view) { return typeof view === 'string' && own.call(VIEW_LEVELS, view); }
  function leaves(view, l) { return sorted(view) && VIEW_LEVELS[view].indexOf(l) < 0; }

  function splitIds(ids) { return String(ids == null ? '' : ids).trim().split(/\s+/).filter(Boolean); }

  function decode(s) {
    try { return decodeURIComponent(String(s).replace(/\+/g, ' ')); } catch (e) { return String(s); }
  }

  // senderOf is the message whose sender s previews on a thread: the one m
  // was typed in (its frame), else the cursor message, if it is one of the
  // thread's inbox messages (ids, as data-attn-ids carries them); else the
  // newest of those. Raw ids in, a raw id (or '') out.
  function senderOf(ids, framed, cursor) {
    var list = splitIds(ids).map(decode);
    if (framed != null && list.indexOf(framed) >= 0) return framed;
    if (cursor != null && list.indexOf(cursor) >= 0) return cursor;
    return list.length ? list[list.length - 1] : '';
  }

  // ---- the phases ----------------------------------------------------------
  // A phase is {title, notes: [{text, bad}], choices: [{key, act, level,
  // label, where, cur, who}]}; act is 'set' (the thread), 'sender' (ask
  // for the preview) or 'rule'.

  // chooser is the first phase for ident ({ids, msgid, level, by}); state
  // carries what the sender preview found ({noSender, error}).
  function chooser(ident, state) {
    state = state || {};
    var notes = [];
    var choices = [];
    var n = splitIds(ident.ids).length;
    var cur = level(ident.level);
    if (n > MAX_IDS) {
      notes.push({ text: 'This thread has ' + n + ' messages in the inbox, more than ' + MAX_IDS + ' can be set at once: it can’t be set as one.', bad: true });
    } else if (n > 0) {
      LEVELS.forEach(function (l, i) {
        var c = { key: String(i + 1), act: 'set', level: l, label: NAMES[l], where: WHERE[l] };
        if (l === cur) {
          var b = by(ident.by);
          c.cur = true;
          c.who = b === 'none' ? 'not judged yet' : 'set by ' + BY[b];
        }
        choices.push(c);
      });
    }
    if (state.noSender) {
      notes.push({ text: 'No single sender to make a rule for: the message has more than one From, or copies of it disagree.' + (choices.length ? ' Only this thread can be set.' : ''), bad: true });
    } else if (ident.msgid) {
      choices.push({ key: 's', act: 'sender', label: 'This sender, always…', where: 'a rule for whoever sent it' });
    }
    if (state.error) notes.push({ text: 'Couldn’t read the sender: ' + state.error, bad: true, untrusted: true });
    return { title: 'Attention', notes: notes, choices: choices };
  }

  // sender is the phase that shows a preview (p, from preview()) before a
  // rule is made from it.
  function sender(p) {
    var v = verification(p);
    var notes = [{ text: v.note, bad: !p.verified }];
    if (p.current && p.current.by === 'user') notes.push({ text: 'Your own choice on this message stays; the rule decides the rest.' });
    notes.push({ text: 'Nothing is saved until you pick a level.' });
    var choices = LEVELS.map(function (l, i) {
      var where = l === 'now' && !raises(p) ? 'held at Today: not verified' : WHERE[l];
      return { key: String(i + 1), act: 'rule', level: l, label: NAMES[l], where: where };
    });
    return {
      title: 'This sender, always', matches: binding(p), sender: v.line,
      message: p.current ? mark(p.current.level, p.current.by) : 'today · not judged yet', notes: notes, choices: choices,
    };
  }

  // keymap is a phase's keys: each choice's, and Escape and q to close.
  function keymap(phase) {
    var m = { Escape: { act: 'close' }, q: { act: 'close' } };
    (phase.choices || []).forEach(function (c) { m[c.key] = c; });
    return m;
  }

  // closes says acting on c ends the dialog (its key is then held).
  function closes(c) { return !!c && (c.act === 'set' || c.act === 'rule' || c.act === 'close'); }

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
  var CAP = { from: 320, list: 255, domain: 253 };

  function bounded(v, n) { return typeof v === 'string' && Array.from(v).length <= n ? v : null; }

  // preview checks GET /attention/{account}/{msgid}'s answer and returns
  // it as {current: {level, by} | null, from, list, domain, verified,
  // token, noSender}, or null when it isn't one. A rule needs a token and
  // exactly one of from or list; anything else offers none.
  function preview(d) {
    if (!d || typeof d !== 'object') return null;
    var out = { current: null, from: '', list: '', domain: '', verified: d.verified === true, token: '', noSender: false };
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
    return out;
  }

  function domainOf(addr) {
    var i = String(addr).lastIndexOf('@');
    return i < 0 ? '' : String(addr).slice(i + 1);
  }

  // raises says a rule from p can ever put mail at Now (decide.go): a From
  // rule for mail signed by From's domain, a list rule only with a
  // signing domain, and either only when this message showed it verified.
  function raises(p) { return p.verified && (p.from ? true : !!p.domain); }

  // binding is what a rule from p matches, in full: every message from
  // the address that names no list, or every message carrying the list's
  // id, signed or not (decide.go matchRule).
  function binding(p) {
    if (p.from) return 'mail from ' + p.from + ' that names no list, signed or not';
    return 'mail on the list ' + p.list + ', signed or not';
  }

  // short is the binding as the status line names it.
  function short(p) { return p.from ? 'mail from ' + p.from : 'the list ' + p.list; }

  // verification says whether this message's sender is verified, and what
  // can be raised to Now: quieter levels apply to everything the rule
  // matches; Now only to mail signed by the domain, and never when this
  // message wasn't (docs/attention.md A4).
  function verification(p) {
    var d = p.from ? domainOf(p.from) : p.domain;
    if (p.from && p.verified) {
      return {
        line: 'this message is signed by ' + d + ' (verified)',
        note: 'Quieter levels apply to all of it. Only mail signed by ' + d + ' can be raised to Now; the rest from this address gets no more than Today.',
      };
    }
    if (p.from) {
      return {
        line: 'this message isn’t signed by ' + d + ' (not verified)',
        note: 'Not verified: a rule can make this address quieter, but not raise it to Now (Now holds at Today).',
      };
    }
    if (p.verified && p.domain) {
      return {
        line: 'this message is from ' + d + ', signed by ' + d + ' (verified)',
        note: 'Quieter levels apply to the whole list. Only its mail from ' + d + ' signed by ' + d + ' can be raised to Now; the rest gets no more than Today.',
      };
    }
    return {
      line: 'no signature by the sender covers the list (not verified)',
      note: 'Not verified: a rule can make this list quieter, but nothing on it can be raised to Now.',
    };
  }

  // ---- words for the status line -------------------------------------------

  function doneText(resp, p) {
    var name = NAMES[level(resp && resp.level)] || '';
    if (resp && resp.action === 'rule') {
      return 'Always ' + name + ' for ' + short(p) + (resp.capped ? ' (held at Today: not verified)' : '');
    }
    return 'Attention: ' + name;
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
    senderOf: senderOf, chooser: chooser, sender: sender, keymap: keymap, closes: closes, Hold: Hold, preview: preview,
    raises: raises, binding: binding, verification: verification, doneText: doneText, undoText: undoText, body: body,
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
  // s previews, on a thread), account, ids (the ids to set), msgid (that
  // message's, url.PathEscape'd), level, by, subject}. ctx (app.js):
  //   live(ident)                ident is still what the page shows
  //   set(ident, level)          the thread's correction; the dialog is closed
  //   rule(ident, preview, lvl)  the rule from the preview's token; closed
  //   flash(text, kind)          the status line
  //   linkText(outcome)          a client's words for an unreached server
  //   onClose()                  the dialog has gone

  var C = null;
  var hold = new Hold();
  var X = function () { return root.Pneu.actions; };

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  function open(ident, e, ctx) {
    if (C || !ident || (e && e.repeat) || !X()) return;
    var c = C = { ident: ident, ctx: ctx, arm: null, dlg: null, fns: {}, abort: null, state: {} };
    c.arm = new (X().Arming)(e ? { code: e.code, key: e.key } : null);
    c.onBlur = function () { if (C === c && !c.arm.armed()) cancel(); };
    window.addEventListener('blur', c.onBlur);
    draw(chooser(ident, c.state));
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

  // act runs choice ch, picked by key event e (null for a click).
  function act(c, ch, e) {
    if (C !== c) return;
    if (closes(ch) && e) hold.start(e);
    if (ch.act === 'close') { cancel(); return; }
    if (ch.act === 'sender') { askSender(e); return; }
    var ident = c.ident, ctx = c.ctx, p = c.preview;
    cancel();
    if (ctx.live && !ctx.live(ident)) { ctx.flash('That thread is no longer open: nothing was changed'); return; }
    if (ch.act === 'set') ctx.set(ident, ch.level);
    else if (ch.act === 'rule') ctx.rule(ident, p, ch.level);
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

  // button is one choice: it acts on a click only when the pointer went
  // down while armed, and on Enter/Space only armed, as actions.js's do.
  function button(c, ch, kids) {
    var b = el('button');
    b.type = 'button';
    b.tabIndex = -1;
    kids.forEach(function (k) { b.appendChild(k); });
    b.addEventListener('click', function (e) {
      e.stopPropagation();
      var ok = C === c && c.downArmed && c.arm.armed();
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

  // draw replaces the dialog's content with phase, its keys keymap's.
  // trigger: the key that moved it on (undefined: the opening key's
  // arming stands).
  function draw(phase, trigger) {
    var c = C;
    var d = ensureDialog();
    if (trigger !== undefined) rearm(c, trigger);
    c.downArmed = false;
    var kids = [el('h2', null, phase.title), subjectLine(c)];
    if (phase.matches) {
      var dest = el('p', 'dest');
      dest.appendChild(el('span', 'label', 'Matches'));
      dest.appendChild(X().field(phase.matches, { cap: 400 }));
      kids.push(dest);
      var dl = el('dl');
      [['Sender', X().field(phase.sender, { cap: 400 })], ['Message', document.createTextNode(phase.message)]].forEach(function (r) {
        dl.appendChild(el('dt', null, r[0]));
        var dd = el('dd');
        dd.appendChild(r[1]);
        dl.appendChild(dd);
      });
      kids.push(dl);
    }
    (phase.notes || []).forEach(function (n) {
      var p = el('p', 'note' + (n.bad ? ' bad' : ''));
      if (n.untrusted) p.appendChild(X().field(n.text, { cap: 300 }));
      else p.textContent = n.text;
      kids.push(p);
    });
    var map = keymap(phase);
    c.fns = {};
    Object.keys(map).forEach(function (k) { c.fns[k] = function (e) { act(c, map[k], e); }; });
    if (phase.choices && phase.choices.length) {
      var ol = el('ol', 'levels');
      phase.choices.forEach(function (ch) {
        var li = el('li', (ch.cur ? 'cur' : '') + (ch.act === 'sender' ? 'rule' : ''));
        var where = el('span', 'where', ch.where || '');
        if (ch.who) where.appendChild(el('span', 'who', ' · ' + ch.who));
        li.appendChild(button(c, ch, [el('kbd', '', ch.key), el('span', 'name', ch.label), where]));
        ol.appendChild(li);
      });
      kids.push(ol);
    }
    if (phase.loading) kids.push(el('p', 'note', phase.loading));
    var bar = el('div', 'actions');
    bar.appendChild(button(c, { act: 'close' }, [el('kbd', '', 'Esc'), el('span', 'name', 'Close')]));
    kids.push(bar);
    d.replaceChildren.apply(d, kids);
    if (!d.open) d.showModal();
    d.focus({ preventScroll: true });
    var arm = c.arm;
    requestAnimationFrame(function () { requestAnimationFrame(function () { arm.rendered(); }); });
  }

  // askSender asks for the preview: what a rule would match, and whether
  // the sender is verified.
  function askSender(e) {
    var c = C;
    draw({ title: 'This sender, always', notes: [], choices: [], loading: 'Reading the sender…' }, e);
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
      if (p.noSender) {
        c.state.noSender = true;
        draw(chooser(c.ident, c.state), null);
        return;
      }
      c.preview = p;
      draw(sender(p), null);
    }).catch(function (err) {
      if (C !== c || (c.abort && c.abort.signal.aborted)) return;
      c.abort = null;
      c.state.error = err && err.message || 'network error';
      draw(chooser(c.ident, c.state), null);
    });
  }

  A.open = open;
  A.cancel = cancel;
  A.cancelFor = cancelFor;
  A.swallow = swallow;
  A.keyup = keyup;
  A.active = function () { return !!C; };
})(this);
