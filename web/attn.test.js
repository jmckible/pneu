// node --test web/attn.test.js — the pure parts of the attention chooser
// (web/static/attn.js): the phases the dialog draws, the keys that pick
// them and the held key, as the dialog runs them. Lives outside web/static
// so the embed doesn't serve it.
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const A = require('./static/attn.js');

const tok = 'a'.repeat(32);
const ids = (n) => Array.from({ length: n }, (_, i) => 'm' + i + '%40x').join(' ');
const pick = (phase, key) => A.keymap(phase)[key];

const P = (d) => A.preview(Object.assign({ token: tok }, d));
const verified = P({ from: 'news@example.org', verified: true, current: { attention: 'today', by: 'auto' } });
const unverified = P({ from: 'shop@example.net', verified: false });
const thread = { ids: 'a%40x b%40x', msgid: 'b%40x', level: 'today', by: 'auto' };
const levels = (ph) => ['1', '2', '3', '4'].map((k) => pick(ph, k) && pick(ph, k).level);
const text = A.plain;
// The sender values of a line, in order.
const values = (parts) => parts.filter((x) => typeof x !== 'string').map((x) => x.v);

test('the chooser: a verified sender starts at always; 1–4 pick, s flips, Esc and q close', () => {
  const ph = A.chooser(thread, { preview: verified });
  assert.equal(ph.scope, 'always');
  assert.deepEqual(levels(ph), ['now', 'today', 'later', 'never']);
  assert.ok(['1', '2', '3', '4'].every((k) => pick(ph, k).act === 'pick'));
  assert.deepEqual(pick(ph, 's'), { act: 'scope', to: 'thread' });
  assert.equal(pick(ph, 'Escape').act, 'close');
  assert.equal(pick(ph, 'q').act, 'close');
  // Only its own keys: nothing from Object.prototype, no view keys.
  for (const k of ['5', '0', 'a', 'z', 'toString', '__proto__', 'constructor', 'hasOwnProperty']) {
    assert.equal(Object.prototype.hasOwnProperty.call(A.keymap(ph), k), false, k);
  }
  // What it binds, drawn with it.
  assert.equal(text(ph.binding.matches), 'mail from news@example.org that names no list, signed or not');
  assert.equal(text(ph.binding.sender), 'this message is signed by example.org (verified)');
  assert.deepEqual(ph.scopes.map((x) => [x.to, x.label, x.on, x.off]), [['always', 'This sender, always', true, false], ['thread', 'Just this thread', false, false]]);
  // The current level, marked with who decided.
  const cur = ph.choices.filter((c) => c.cur);
  assert.equal(cur.length, 1);
  assert.equal(cur[0].level, 'today');
  assert.equal(cur[0].who, 'set by pneu');
  assert.equal(A.chooser({ ids: 'a%40x', msgid: 'a%40x', level: 'later', by: 'none' }).choices.find((c) => c.cur).who, 'not judged yet');
  // A level ends the dialog; s moves it on.
  assert.equal(A.closes(pick(ph, '3')), true);
  assert.equal(A.closes(pick(ph, 's')), false);
  assert.equal(A.closes(pick(ph, 'Escape')), true);
  // The user's flip stands; s flips back.
  const th = A.chooser(thread, { preview: verified, scope: 'thread' });
  assert.equal(th.scope, 'thread');
  assert.deepEqual(pick(th, 's'), { act: 'scope', to: 'always' });
  assert.equal(pick(th, '1').where, 'Inbox, counted on the bar');
  assert.equal(pick(th, '1').lines, undefined);
});

test('the chooser: the default scope is always only for a verified binding that is not GitHub’s', () => {
  assert.equal(A.scopeDefault(verified), 'always');
  assert.equal(A.scopeDefault(unverified), 'thread');
  assert.equal(A.scopeDefault(P({ list: 'team.example.org', domain: 'example.org', verified: true })), 'always');
  assert.equal(A.scopeDefault(P({ list: 'team.example.org', verified: false })), 'thread');
  assert.equal(A.scopeDefault(P({ list: 'widgets.example-org.github.com', domain: 'github.com', verified: true, github: true })), 'thread');
  assert.equal(A.scopeDefault(P({ from: 'notifications@github.com', verified: true, github: true })), 'thread');
  assert.equal(A.scopeDefault(null), 'thread');
  // Unverified: this thread first, always still there to choose.
  const u = A.chooser(thread, { preview: unverified });
  assert.equal(u.scope, 'thread');
  assert.deepEqual(pick(u, 's'), { act: 'scope', to: 'always' });
  assert.equal(u.scopes[0].off, false);
  // A list says so.
  assert.equal(A.chooser(thread, { preview: P({ list: 'team.example.org', verified: false }) }).scopes[0].label, 'This list, always');
});

test('the chooser: while the preview is read only the thread can act, and only once picked', () => {
  const ph = A.chooser(thread, { loading: true });
  assert.equal(ph.scope, '');
  assert.equal(ph.binding, null);
  assert.equal(ph.loading, true);
  for (const k of ['1', '2', '3', '4']) assert.equal(pick(ph, k), undefined, k);
  assert.ok(ph.choices.every((c) => c.off));
  assert.deepEqual(ph.scopes.map((x) => [x.to, x.on, x.off]), [['always', false, true], ['thread', false, false]]);
  assert.deepEqual(pick(ph, 's'), { act: 'scope', to: 'thread' });
  const th = A.chooser(thread, { loading: true, scope: 'thread' });
  assert.equal(th.scope, 'thread');
  assert.equal(pick(th, '3').level, 'later');
  // A user's always before the preview is drawn is no scope.
  assert.equal(A.scopeOf(thread, { loading: true, scope: 'always' }), '');
  // The preview lands: the thread the user picked stays.
  assert.equal(A.scopeOf(thread, { preview: verified, scope: 'thread' }), 'thread');
});

test('the chooser: no sender, a failed or refused preview, offer the thread alone', () => {
  assert.equal(A.chooser({ ids: 'a%40x', msgid: '', level: 'today' }).scope, 'thread');
  const ph = A.chooser({ ids: 'a%40x', msgid: 'a%40x', level: 'today' }, { noSender: true });
  assert.equal(ph.scope, 'thread');
  assert.equal(pick(ph, 's'), undefined);
  assert.equal(pick(ph, '3').act, 'pick');
  assert.deepEqual(ph.scopes.map((x) => x.to), ['thread']);
  assert.match(text(ph.notes[0].parts), /^No single sender .* Only this thread can be set\.$/);
  const err = A.chooser({ ids: 'a%40x', msgid: 'a%40x', level: 'today' }, { error: 'busy' });
  assert.equal(err.scope, 'thread');
  assert.equal(pick(err, 's'), undefined);
  assert.equal(pick(err, '2').level, 'today');
  assert.equal(text(err.notes[0].parts), 'Couldn’t read the sender: busy. Only this thread can be set.');
  // The error's words are a value of their own, never the page's.
  assert.deepEqual(values(err.notes[0].parts), ['busy']);
  assert.equal(err.notes[0].bad, true);
  // A preview without a token is no rule.
  assert.equal(A.scopeOf(thread, { preview: Object.assign({}, verified, { token: '' }) }), 'thread');
});

test('the chooser: past 500 inbox messages a binding that defaults to the thread acts only once always is picked', () => {
  const ulist = P({ list: 'team.example.org', verified: false });
  const gh = P({ list: 'widgets.example-org.github.com', domain: 'github.com', verified: true, github: true });
  for (const [name, p] of [['an unsigned address', unverified], ['an unsigned list', ulist], ['a verified GitHub list', gh]]) {
    const at = A.chooser({ ids: ids(500), msgid: 'm1%40x', level: 'today' }, { preview: p });
    assert.equal(at.scope, 'thread', name);
    assert.equal(at.notes.length, 0, name);
    const st = { preview: p };
    const over = A.chooser({ ids: ids(501), msgid: 'm1%40x', level: 'today' }, st);
    assert.equal(over.scope, '', name);
    for (const k of ['1', '2', '3', '4']) assert.equal(pick(over, k), undefined, name + ' ' + k);
    assert.ok(over.choices.every((c) => c.off), name);
    assert.deepEqual(over.scopes.map((x) => [x.to, x.on, x.off]), [['always', false, false], ['thread', false, true]], name);
    assert.match(text(over.notes[0].parts), /501 messages .* can’t be set as one\. To make a rule instead, pick “This (sender|list), always”\.$/, name);
    // s (or the button) picks always; then a level makes the rule.
    assert.deepEqual(pick(over, 's'), { act: 'scope', to: 'always' }, name);
    const picked = A.chooser({ ids: ids(501), msgid: 'm1%40x', level: 'today' }, Object.assign({}, st, { scope: 'always' }));
    assert.equal(picked.scope, 'always', name);
    assert.equal(pick(picked, '3').level, 'later', name);
    assert.equal(pick(picked, 's'), undefined, name);
    assert.doesNotMatch(text(picked.notes[0].parts), /To make a rule/, name);
  }
  // A verified binding that isn't GitHub's still starts at always.
  const over = A.chooser({ ids: ids(501), msgid: 'm1%40x', level: 'today' }, { preview: verified });
  assert.equal(over.scope, 'always');
  assert.equal(pick(over, 's'), undefined);
  assert.equal(over.scopes[1].off, true);
  assert.match(text(over.notes[0].parts), /501 messages .* can’t be set as one\.$/);
  // Nothing at all when the sender can't be read either.
  const none = A.chooser({ ids: ids(501), msgid: 'm1%40x' }, { noSender: true });
  assert.deepEqual(none.choices, []);
  assert.equal(none.scope, '');
  // Nor while it is read.
  assert.equal(A.chooser({ ids: ids(501), msgid: 'm1%40x' }, { loading: true }).scope, '');
});

test('the chooser: what Now does under the rule, this message and later mail apart', () => {
  const now = (p) => pick(A.chooser(thread, { preview: p, scope: 'always' }), '1');
  assert.deepEqual(now(verified).lines, ['This message: Now', 'later mail: Now when signed by the sender’s domain, else Today']);
  // The row says this message's part; the line under the scope both.
  assert.equal(now(verified).where, 'This message: Now');
  assert.equal(A.chooser(thread, { preview: verified }).now, 'This message: Now; later mail: Now when signed by the sender’s domain, else Today.');
  assert.equal(A.chooser(thread, { preview: verified, scope: 'thread' }).now, '');
  assert.deepEqual(now(unverified).lines, ['This message: Today (not verified)', 'later mail: Now when signed by the sender’s domain, else Today']);
  assert.deepEqual(now(P({ list: 'team.example.org', domain: 'example.org', verified: true })).lines,
    ['This message: Now', 'later mail: Now when from and signed by the sender’s domain, else Today']);
  // A list nothing signed: that first, a bot's or not.
  const unsigned = ['Nothing on this list can reach Now', 'this message stays at Today'];
  assert.deepEqual(now(P({ list: 'team.example.org', verified: false })).lines, unsigned);
  assert.deepEqual(now(P({ list: 'widgets.example-org.github.com', verified: false, github: true, bot: true })).lines, unsigned);
  // A verified repository's list from a bot: the bot's notices stay at
  // Today, the list's verified mail from people goes to Now.
  assert.deepEqual(now(P({ list: 'widgets.example-org.github.com', domain: 'github.com', verified: true, github: true, bot: true })).lines,
    ['This message: Today, a GitHub bot never interrupts', 'later mail: this bot’s notices stay at Today; the list’s verified mail from people goes to Now']);
  assert.deepEqual(now(P({ from: 'notifications@github.com', verified: true, github: true, bot: true })).lines,
    ['This message: Today, a GitHub bot never interrupts', 'later mail: this bot’s notices stay at Today; this address’s verified mail from people goes to Now']);
  // In the thread's scope, Now is the thread's own.
  assert.equal(pick(A.chooser(thread, { preview: unverified }), '1').where, 'Inbox, counted on the bar');
  // The user's own verdict on the message stays under a rule.
  const mine = A.chooser(thread, { preview: P({ from: 'news@example.org', verified: true, current: { attention: 'later', by: 'user' } }) });
  assert.match(text(mine.notes[0].parts), /Your own choice on this message stays/);
});

test('the binding: what a rule matches, and what can reach Now', () => {
  const ph = A.chooser(thread, { preview: verified });
  assert.match(text(ph.binding.note), /^Quieter levels apply to all of it\. Only mail signed by example\.org can be raised to Now/);
  assert.equal(ph.binding.bad, false);
  // A list rule matches the List-Id whoever signed it; Now only for mail
  // the domain signed.
  const list = A.chooser(thread, { preview: P({ list: 'team.example.org', domain: 'example.org', verified: true }) }).binding;
  assert.equal(text(list.matches), 'mail on the list team.example.org, signed or not');
  assert.equal(text(list.sender), 'this message is from and signed by example.org (verified)');
  assert.match(text(list.note), /^Quieter levels apply to the whole list\. Only its mail from and signed by example\.org can be raised to Now/);
  const ulist = A.chooser(thread, { preview: P({ list: 'team.example.org', verified: false }) }).binding;
  assert.equal(text(ulist.matches), 'mail on the list team.example.org, signed or not');
  assert.equal(text(ulist.sender), 'no signature by the sender covers the list (not verified)');
  assert.match(text(ulist.note), /nothing on it can be raised to Now/);
  assert.equal(ulist.bad, true);
  const ufrom = A.chooser(thread, { preview: unverified }).binding;
  assert.equal(text(ufrom.sender), 'this message isn’t signed by example.net (not verified)');
  assert.match(text(ufrom.note), /Now holds this message at Today\. .* only its mail signed by example\.net can reach Now/);
});

test('the binding: each sender value its own field, whole, once a line; the mark never cut', () => {
  // A domain at its 253 code points, carrying a right-to-left override.
  const domain = ('\u202e' + 'a'.repeat(60) + '.').repeat(4).slice(0, 240) + '.tail.example';
  assert.equal(Array.from(domain).length, 253);
  const list = 'l'.repeat(255);
  const p = P({ list, domain, verified: true });
  assert.notEqual(p, null);
  const b = A.chooser(thread, { preview: p }).binding;
  for (const [name, parts] of [['matches', b.matches], ['sender', b.sender], ['note', b.note]]) {
    // The page's words are strings with no sender text in them; each value
    // stands alone, bounded by its own cap, not the line's.
    for (const x of parts) {
      if (typeof x === 'string') assert.ok(!x.includes('\u202e') && !x.includes('tail.example') && !x.includes('lll'), name + ': ' + x);
      else assert.ok(Array.from(x.v).length <= x.cap, name);
    }
  }
  assert.deepEqual(values(b.matches), [list]);
  assert.deepEqual(values(b.sender), [domain]);
  assert.deepEqual(values(b.note), [domain]);
  // The statement and its mark are the page's, after the value.
  assert.equal(b.sender[b.sender.length - 1], ' (verified)');
  assert.equal(b.sender[0], 'this message is from and signed by ');
  // An address: its domain named once, as its own value.
  const from = 'x@' + domain;
  const f = A.chooser(thread, { preview: P({ from, verified: false }) }).binding;
  assert.deepEqual(values(f.matches), [from]);
  assert.deepEqual(values(f.sender), [domain]);
  assert.equal(f.sender[f.sender.length - 1], ' (not verified)');
});

test('the recent mail: its own field, bounded, or none', () => {
  const r = [{ subject: '<img src=x onerror=alert(1)>', date: 'Sep 19' }, { subject: '', date: '9:04 AM' }];
  assert.deepEqual(P({ from: 'a@b', recent: r }).recent, r);
  assert.deepEqual(A.chooser(thread, { preview: P({ from: 'a@b', recent: r }) }).recent, r);
  assert.deepEqual(P({ from: 'a@b', recent: [] }).recent, []);
  for (const bad of [
    null, undefined, 'x', {}, [null], [{ subject: 1, date: 'x' }], [{ subject: 'x' }], [{ subject: 'x'.repeat(201), date: 'x' }],
    [{ subject: 'x', date: 'x'.repeat(17) }], Array.from({ length: 6 }, () => ({ subject: 's', date: 'd' })),
  ]) {
    const p = P({ from: 'a@b', recent: bad });
    assert.notEqual(p, null, JSON.stringify(bad));
    assert.equal(p.recent, null, JSON.stringify(bad));
  }
  // 200 code points, not UTF-16 units.
  assert.notEqual(P({ from: 'a@b', recent: [{ subject: '😀'.repeat(200), date: 'x' }] }).recent, null);
  // Drawn only with a rule's preview.
  assert.equal(A.chooser(thread, { noSender: true }).recent, null);
});

test('Hold swallows the confirming key, repeats included, until its keyup', () => {
  const h = new A.Hold();
  const three = { key: '3', code: 'Digit3' };
  assert.equal(h.keydown(three), false);
  h.start(three);
  assert.equal(h.keydown({ key: '3', code: 'Digit3', repeat: true }), true);
  assert.equal(h.keydown({ key: '3', code: 'Digit3', repeat: true }), true);
  assert.equal(h.keydown({ key: 'j', code: 'KeyJ' }), false);
  h.keyup({ key: 'j', code: 'KeyJ' });
  assert.equal(h.keydown({ key: '3', code: 'Digit3' }), true);
  h.keyup(three);
  assert.equal(h.keydown({ key: '3', code: 'Digit3' }), false);
  // Without a code, the key, either case.
  h.start({ key: 'q' });
  assert.equal(h.keydown({ key: 'Q' }), true);
  h.clear();
  assert.equal(h.keydown({ key: 'q' }), false);
  h.start(null);
  assert.equal(h.keydown(three), false);
});

test('senderOf: the framed message, else the cursor, if in the inbox; else the newest', () => {
  const inbox = 'a%40x CA%2Bb%40x c%40x';
  assert.equal(A.senderOf(inbox, 'CA+b@x', 'c@x'), 'CA+b@x');
  assert.equal(A.senderOf(inbox, null, 'a@x'), 'a@x');
  assert.equal(A.senderOf(inbox, 'sent@x', 'a@x'), 'a@x');
  assert.equal(A.senderOf(inbox, 'sent@x', 'also-sent@x'), 'c@x');
  assert.equal(A.senderOf('', 'a@x', 'a@x'), '');
});

test('mark says the level and who decided, from the closed sets only', () => {
  assert.equal(A.mark('later', 'user'), 'later · by you');
  assert.equal(A.mark('now', 'rule'), 'now · by your rule');
  assert.equal(A.mark('today', 'model'), 'today · by the model');
  assert.equal(A.mark('never', 'auto'), 'noise · by pneu'); // the list's name, never the stored word
  assert.equal(A.mark('today', 'none'), 'today · not judged yet');
  assert.equal(A.mark('today', 'constructor'), 'today · not judged yet');
  assert.equal(A.mark('urgent', 'user'), '');
  assert.equal(A.mark('__proto__', 'user'), '');
});

test('a correction leaves a list only when the list does not show its level', () => {
  assert.equal(A.leaves('inbox', 'later'), true);
  assert.equal(A.leaves('inbox', 'never'), true);
  assert.equal(A.leaves('inbox', 'now'), false);
  assert.equal(A.leaves('inbox', 'today'), false);
  assert.equal(A.leaves('later', 'later'), false);
  assert.equal(A.leaves('later', 'today'), true);
  assert.equal(A.leaves('noise', 'never'), false);
  assert.equal(A.leaves('noise', 'now'), true);
  for (const v of ['starred', 'all', 'search', 'sent', '', undefined, 'hasOwnProperty']) {
    assert.equal(A.leaves(v, 'never'), false, String(v));
    assert.equal(A.sorted(v), false, String(v));
  }
});

test('preview: no single sender offers the thread alone', () => {
  const p = A.preview({ current: { attention: 'later', by: 'user' }, reason: 'no-sender' });
  assert.equal(p.noSender, true);
  assert.equal(p.token, '');
  assert.deepEqual(p.current, { level: 'later', by: 'user' });
});

test('preview: anything else is refused', () => {
  const bad = [
    null, 'x', 42, [],
    { from: 'a@b', token: 'short' },
    { from: 'a@b', token: tok.toUpperCase() },
    { from: 'a@b' },
    { token: tok },
    { from: 'a@b', list: 'l.example', token: tok },
    { from: 'a@b', domain: 'b', token: tok },
    { from: 7, token: tok },
    { from: 'x'.repeat(321), token: tok },
    { list: 'l'.repeat(256), token: tok },
    { from: 'a@b', token: tok, reason: 'other' },
    { from: 'a@b', token: tok, current: { attention: 'urgent', by: 'user' } },
    { from: 'a@b', token: tok, current: 'today' },
  ];
  for (const d of bad) assert.equal(A.preview(d), null, JSON.stringify(d));
  assert.equal(A.preview({ from: 'a@b', token: tok, current: { attention: 'now', by: '<b>' } }).current.by, 'none');
  assert.equal(A.preview({ from: 'a@b', verified: 'true', token: tok }).verified, false);
  const g = A.preview({ from: 'a@b', github: 'true', bot: 1, token: tok });
  assert.equal(g.github, false);
  assert.equal(g.bot, false);
});

test('status lines', () => {
  assert.equal(A.doneText({ action: 'attention', level: 'later' }), 'This thread goes to the Later list');
  assert.equal(A.doneText({ action: 'attention', level: 'never' }), 'This thread goes to the Noise list');
  assert.equal(A.doneText({ action: 'attention', level: 'today' }), 'This thread goes to Inbox');
  // A rule's names no sender; at Now it says what the chooser said.
  const p = A.preview({ from: 'shop@example.net', verified: false, token: tok });
  assert.equal(A.doneText({ action: 'rule', level: 'now', capped: true }, p),
    'Mail from this sender goes to Inbox, counted on the bar. This message: Today (not verified); later mail: Now when signed by the sender’s domain, else Today.');
  const bot = A.preview({ list: 'w.o.github.com', domain: 'github.com', verified: true, github: true, bot: true, token: tok });
  assert.equal(A.doneText({ action: 'rule', level: 'now', capped: true }, bot),
    'Mail on this list goes to Inbox, counted on the bar. This message: Today, a GitHub bot never interrupts; later mail: this bot’s notices stay at Today; the list’s verified mail from people goes to Now.');
  const ubot = A.preview({ list: 'w.o.github.com', verified: false, github: true, bot: true, token: tok });
  assert.equal(A.doneText({ action: 'rule', level: 'now', capped: true }, ubot), 'Mail on this list goes to Inbox, counted on the bar. Nothing on this list can reach Now; this message stays at Today.');
  // The server's word that this message held wins over the page's reading.
  const v = A.preview({ from: 'news@example.org', verified: true, token: tok });
  assert.match(A.doneText({ action: 'rule', level: 'now', capped: true }, v), /This message: Today/);
  assert.match(A.doneText({ action: 'rule', level: 'now' }, v), /This message: Now/);
  const l = A.preview({ list: 'team.example.org', verified: false, token: tok });
  assert.equal(A.doneText({ action: 'rule', level: 'never' }, l), 'Mail on this list goes to the Noise list');
  assert.equal(A.doneText({ action: 'rule', level: 'never' }, p), 'Mail from this sender goes to the Noise list');
  assert.equal(A.doneText({ action: 'rule', level: 'later' }, p), 'Mail from this sender goes to the Later list');
  assert.equal(A.NAMES.never, 'Noise');
  for (const x of ['now', 'today', 'later', 'never']) assert.doesNotMatch(A.doneText({ action: 'rule', level: x }, p) + A.doneText({ action: 'attention', level: x }), /Never|Always/);
  for (const x of [p, bot, ubot, v, l]) assert.doesNotMatch(A.doneText({ action: 'rule', level: 'now' }, x), /example|github\.com|w\.o\./);
  assert.equal(A.undoText('attention', { ids: ['a', 'b'] }), 'Undid the attention change');
  assert.equal(A.undoText('attention', { ids: [], kept: 2 }), 'Changed since; left as it is');
  assert.equal(A.undoText('attention', { ids: ['a'], kept: 1 }), 'Undid the attention change · 1 message changed since kept');
  assert.equal(A.undoText('rule', {}), 'Undid the rule');
  assert.equal(A.undoText('rule', { ruleKept: true }), 'The rule changed since; left as it is');
});

test('the form and the preview URL', () => {
  const b = new URLSearchParams(A.body('personal', '  a%40b  c%2Bd ', 'later'));
  assert.equal(b.get('account'), 'personal');
  assert.equal(b.get('ids'), 'a%40b c%2Bd');
  assert.equal(b.get('level'), 'later');
  assert.equal(b.get('thread'), null);
  assert.equal(A.previewURL('a/b', 'x%40y'), '/attention/a%2Fb/x%40y');
});
