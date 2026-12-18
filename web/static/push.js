// push.js — the pure half of the sync details' instant mail lines,
// contacts lines, attention lines and polling note (docs/push.md D7,
// docs/contacts.md C9, docs/attention.md): an account's push and
// contacts health in words, the command that fixes each, its attention,
// and the poll delay as the engine has it. No DOM;
// app.js builds the nodes with textContent and web/push.test.js runs
// these under node --test. Nothing here touches the status line: push
// never turns anything red, and only R shows Checking….
(function (root) {
  'use strict';

  function own(o, k) { return Object.prototype.hasOwnProperty.call(o, k); }

  // The push manager's closed vocabulary (control.PushStates and the two
  // reason lists); absent is off. A reason's fix: run (the account's
  // `pneu account push`), init (`pneu push init --reconsent`), explain
  // (`pneu account push` prints the fix in full), or none.
  var PLAIN = { starting: 'starting', listening: 'listening · no message since pneu started', quiet: 'quiet · nothing in 24h' };
  var REAUTH = {
    'owner-reauth': { words: "the push owner's Google grant expired or was revoked", fix: 'init' },
    'mailbox-reauth': { words: "this mailbox's grant for instant mail expired or was revoked", fix: 'run' },
  };
  var FAILING = {
    'api-disabled': { words: "an API isn't enabled in the push project", fix: 'explain' },
    permission: { words: 'the push owner lacks permission in the push project', fix: 'explain' },
    'org-policy': { words: 'an organization policy refused it', fix: 'explain' },
    network: { words: "can't reach Google; it keeps trying", fix: 'none' },
    'watch-expired': { words: "Gmail's watch lapsed", fix: 'run' },
    unknown: { words: 'something went wrong', fix: 'run' },
  };
  var DELIVERY_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/;

  // line is an account's instant mail line: { text, fix }, fix null or
  // { lead, command, tail } (the command shown as code). push is the
  // account view's push (absent: off). o: word (the account name as a
  // command shows it), server (the server's name on a client, else
  // null), now (ms), ago (app.js's age words).
  function line(push, o) {
    var p = push && typeof push === 'object' ? push : {};
    var st = typeof p.state === 'string' ? p.state : '';
    if (st === 'delivering') {
      var t = typeof p.lastDelivery === 'string' && DELIVERY_RE.test(p.lastDelivery) ? Date.parse(p.lastDelivery) : NaN;
      return { text: 'Instant: delivering' + (isNaN(t) ? '' : ' · last message ' + o.ago(Math.max(0, o.now - t))), fix: null };
    }
    if (own(PLAIN, st)) return { text: 'Instant: ' + PLAIN[st], fix: null };
    var table = st === 'reauth' ? REAUTH : st === 'failing' ? FAILING : null;
    if (!table) return { text: 'Instant: off', fix: null };
    var r = typeof p.reason === 'string' && own(table, p.reason) ? table[p.reason] : FAILING.unknown;
    return { text: 'Instant: failing — ' + r.words, fix: fix(r.fix, o) };
  }

  // fix words a reason's fix. On a client the command runs in a terminal
  // there, over SSH on the server, consent opening in this browser, as
  // `pneu account auth` does (link.js reauthHelp).
  function fix(kind, o) {
    if (kind === 'none') return null;
    var command = kind === 'init' ? 'pneu push init --reconsent' : 'pneu account push ' + o.word;
    var where = o.server ? ' in a terminal on this machine (it runs on ' + o.server + ' over SSH and opens Google here if it needs to)' : '';
    if (kind === 'explain') {
      return { lead: '', command: command, tail: ' prints the fix' + (o.server ? '; run it' + where : '') + '.' };
    }
    return { lead: 'Run ', command: command, tail: where + '.' };
  }

  // Contacts' health (control.ContactsStates; absent is off). fix:
  // reconsent (the account's `pneu account contacts --reconsent`), again
  // (`pneu account contacts` again, or a restart: nothing retries a
  // refused file or a cache that never opened), or none.
  var CONTACTS = {
    starting: { words: 'starting · photos come after the first pass', fix: 'none' },
    ok: { words: 'on · the address book is up to date', fix: 'none' },
    consent: { words: 'consent needed: the contacts grant expired or was revoked', fix: 'reconsent' },
    identity: { words: "consent needed: the grant doesn't prove it's this account's address", fix: 'reconsent' },
    'api-disabled': { words: "the People API isn't enabled in the push project (INSTALL.md, Sender photos)", fix: 'none' },
    'too-many': { words: 'over 20,000 people; the last list that fit is kept', fix: 'none' },
    full: { words: 'the photo cache is full (64 MiB); new photos wait', fix: 'none' },
    failing: { words: "something went wrong; the server's log names the step", fix: 'again' },
  };

  // contacts is an account's contacts line, { text, fix } as line's, or
  // null when contacts is off: an off account shows no line. c is the
  // account view's contacts (absent: off); o as line's.
  function contacts(c, o) {
    if (typeof c !== 'string' || !own(CONTACTS, c)) return null;
    var r = CONTACTS[c];
    var text = 'Contacts: ' + r.words;
    var command = 'pneu account contacts ' + o.word;
    if (r.fix === 'reconsent') {
      var where = o.server ? ' in a terminal on this machine (it runs on ' + o.server + ' over SSH and opens Google here)' : '';
      return { text: text, fix: { lead: 'Run ', command: command + ' --reconsent', tail: where + '.' } };
    }
    if (r.fix === 'again') {
      var there = o.server ? ' in a terminal on this machine (it runs on ' + o.server + ' over SSH and opens Google here if it needs to)' : '';
      return { text: text, fix: { lead: 'Run ', command: command, tail: ' again' + there + ', or restart pneu' + (o.server ? ' on ' + o.server : '') + '.' } };
    }
    return { text: text, fix: null };
  }

  // seconds is an account view's pollEvery, or 0 when it has none.
  function seconds(a) {
    var n = a && a.pollEvery;
    return typeof n === 'number' && n % 1 === 0 && n >= 1 && n <= 86400 ? n : 0;
  }

  // every words a delay in seconds: 30s, 4m, 2h.
  function every(s) {
    if (s < 60) return s + 's';
    if (s < 3600) return Math.round(s / 60) + 'm';
    return Math.round(s / 3600) + 'h';
  }

  // poll is the polling note: { foot, per }. foot is the details' footer,
  // the shortest delay among the ready accounts (others are waiting on
  // setup and look again sooner), else fallback (the page's data-every,
  // in seconds); per maps each ready account polling slower than that
  // (backing off after failures) to its own note, with no prototype: an
  // account may be called constructor.
  function poll(accounts, fallback) {
    var ready = (accounts || []).filter(function (a) { return a && a.state === 'ready' && seconds(a); });
    var base = ready.length ? Math.min.apply(null, ready.map(seconds)) : fallback;
    var per = Object.create(null);
    ready.forEach(function (a) {
      if (seconds(a) > base) per[a.name] = 'checks every ' + every(seconds(a)) + ' while failing';
    });
    return { foot: 'Checks every ' + every(base), per: per };
  }

  // An account view's attention (web.AttentionView, absent when off): the
  // mode and, when not ok, the engine's health and the model's state, all
  // closed sets. Any health but ok sends the account's mail to Inbox
  // (docs/attention.md). Where mail goes is said by the mode: never a
  // program's path.
  var MODES = {
    rules: 'on · rules only, no model',
    claude: 'on · rules, then Claude (Anthropic, through the claude CLI)',
    exec: 'on · rules, then your own program (a program on this machine)',
  };
  // A model's state (web.ModelView) and its reason (model.Code).
  var WAITING = {
    timeout: 'a call timed out',
    exit: 'a call failed',
    output: 'a call printed too much',
    malformed: "a call's output didn't read",
    failed: 'the model reported a failure, such as a usage limit',
    answer: "the model's answer wasn't one pneu accepts",
    start: "the program didn't start",
    'no-binary': "the program wasn't there",
    ledger: "its call ledger doesn't read or write",
  };
  var DISABLED = {
    'no-binary': "its program wasn't found when pneu started",
    tools: 'a run had tools',
    mcp: 'a run loaded an MCP server',
    'api-key': 'a run used an API key, not your login',
    tokens: 'a run read more than pneu sent it',
    untrusted: "its program isn't one pneu runs: a script outside a root-owned directory, or a file or directory others can write",
    env: "its environment couldn't be made: no user database entry, or core dumps couldn't be turned off",
  };

  function model(m) {
    if (!m || typeof m !== 'object' || typeof m.state !== 'string') return '';
    var why = function (set) {
      return typeof m.reason === 'string' && own(set, m.reason) ? set[m.reason] : 'something went wrong';
    };
    switch (m.state) {
      case 'waiting':
        // A message's mail didn't read: that message waits, the rest go on.
        if (m.reason === 'mail') return "some mail didn't read from the database; the model tries it again within the hour and goes on with the rest";
        return 'the model is paused: ' + why(WAITING) + '; it tries again within the hour';
      case 'capped': return "the model reached today's limit of calls; it goes on after midnight UTC";
      case 'disabled': return 'the model is off until pneu restarts: ' + why(DISABLED);
    }
    return '';
  }
  // The owner's notes (web.NotesView): in use, refused for a reason
  // (model.NotesCode), or none, which says nothing.
  var NOTES = {
    symlink: 'it is a symlink',
    'not-regular': "it isn't a regular file",
    owner: "it isn't yours",
    writable: 'others can write it',
    'too-large': 'it is over 4 KiB',
    encoding: "it isn't UTF-8",
    control: 'it holds a control character',
    unreadable: "it can't be read",
  };

  function notes(n) {
    if (!n || typeof n !== 'object') return '';
    if (n.used === true) return 'your notes in use';
    if (n.reason === undefined) return '';
    return "your notes weren't read: " + (typeof n.reason === 'string' && own(NOTES, n.reason) ? NOTES[n.reason] : 'something went wrong');
  }
  var HEALTH = {
    'store-unreadable': "its verdict file doesn't read",
    'store-unwritable': 'the last write of its verdicts failed',
    'mail-unreadable': "its last pass couldn't read the mail",
    'store-locked': 'another pneu holds the verdicts',
    'store-full': 'your own verdicts fill its file, so new mail goes unjudged',
  };

  function attention(v) {
    var a = v && typeof v === 'object' ? v : {};
    if (typeof a.mode !== 'string' || !own(MODES, a.mode)) return 'Attention: off';
    var text = 'Attention: ' + MODES[a.mode];
    if (a.health !== undefined) {
      var why = typeof a.health === 'string' && own(HEALTH, a.health) ? HEALTH[a.health] : 'something went wrong';
      text += ' — ' + why + '; everything shows in Inbox';
    }
    if (a.mode === 'rules') return text;
    var n = notes(a.notes);
    if (n) text += ' · ' + n;
    var m = model(a.model);
    return m ? text + ' · ' + m : text;
  }

  var api = { line: line, contacts: contacts, poll: poll, every: every, attention: attention };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else (root.Pneu = root.Pneu || {}).push = api;
})(this);
