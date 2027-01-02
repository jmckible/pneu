// triage.js — the pure half of triage: POST /tag bodies, selection after a
// removal, the undo stack, id normalisation. No DOM, no fetch; app.js wires
// these to the page and web/triage.test.js runs them under node --test.
(function (root) {
  'use strict';

  // The server's undoDepth (tag.go). Both hold only undoable actions (read-on-
  // open is on neither), so an id this stack keeps is still on the server.
  var UNDO_CAP = 20;
  var MAX_IDS = 500; // tag.go's maxTagIDs: the phone's cap
  var DESK_MAX_IDS = 5000; // tag.go's maxDeskIDs

  // body builds the urlencoded form tag.go reads: the action, the account
  // and the ids the page rendered, never a thread (the server would take
  // the thread as it is now, a reply that came after the render with it).
  // ids are passed through as the page carries them (data-msgids:
  // url.QueryEscape'd, data-msgid: url.PathEscape'd); the server
  // PathUnescapes each token after the form layer has undone
  // URLSearchParams' own encoding.
  function body(action, opts) {
    opts = opts || {};
    var p = new URLSearchParams();
    p.set('action', action);
    if (action === 'undo') {
      if (opts.id) p.set('id', opts.id);
      return p.toString();
    }
    if (opts.account) p.set('account', opts.account);
    var ids = Array.isArray(opts.ids) ? opts.ids.join(' ') : String(opts.ids || '');
    ids = ids.trim().split(/\s+/).filter(Boolean).join(' ');
    if (ids) p.set('ids', ids);
    return p.toString();
  }

  // splitIds turns a data-msgids value into its tokens.
  function splitIds(v) {
    return String(v || '').trim().split(/\s+/).filter(Boolean);
  }

  // decodeId maps any of the page's encodings (QueryEscape in data-msgids
  // and responses, PathEscape in data-msgid) to the raw Message-ID, so ids
  // from different sources compare equal. Ids never contain spaces, and
  // QueryEscape writes a literal '+' as %2B, so '+' is never a space here.
  function decodeId(s) {
    try { return decodeURIComponent(s); } catch (e) { return s; }
  }

  // nextIndex is the row to select after removing index i, with n rows left:
  // the one that slid into its place, or the new last row at the end.
  function nextIndex(i, n) {
    if (n <= 0) return -1;
    return i < n ? i : n - 1;
  }

  // Undo stack, oldest first, capped. Pure: every call returns a new array.
  // A sweep's entry holds one server entry per write it made, an account's
  // trash or archive (sweep), and counts as that many, so the stack never keeps more ids
  // than the server's ring. The ring forgets a group's oldest parts first,
  // so the stack does too: the group keeps the parts still in reach and
  // names the accounts it lost (lost), and goes only with its last part.
  function push(stack, entry, cap) {
    cap = cap || UNDO_CAP;
    var out = (Array.isArray(stack) ? stack : []).concat([entry]);
    var n = 0;
    for (var i = out.length - 1; i >= 0; i--) {
      var w = weight(out[i]);
      if (n + w <= cap) { n += w; continue; }
      var kept = out.slice(i + 1);
      if (cap > n && Array.isArray(out[i].sweep)) kept.unshift(trimSweep(out[i], cap - n));
      return kept;
    }
    return out;
  }

  function weight(e) { return e && Array.isArray(e.sweep) ? Math.max(e.sweep.length, 1) : 1; }

  // trimSweep is group entry e with only its newest room parts.
  function trimSweep(e, room) {
    var c = {};
    Object.keys(e).forEach(function (k) { c[k] = e[k]; });
    var cut = e.sweep.length - room;
    c.sweep = e.sweep.slice(cut);
    c.lost = (Array.isArray(e.lost) ? e.lost : []).concat(e.sweep.slice(0, cut).map(function (p) { return p.account; }));
    return c;
  }

  // sweepDrop is stack with part partId gone from the group entry id, its
  // outcome known; the group goes with its last part. Anything else, or a
  // stack without that entry, is answered as it was.
  function sweepDrop(stack, id, partId) {
    stack = Array.isArray(stack) ? stack : [];
    var i;
    for (i = stack.length - 1; i >= 0; i--) if (stack[i] && stack[i].id === id) break;
    var e = stack[i];
    if (i < 0 || !Array.isArray(e.sweep)) return stack;
    var parts = e.sweep.filter(function (p) { return p.id !== partId; });
    if (parts.length === e.sweep.length) return stack;
    var out = stack.slice();
    if (!parts.length) { out.splice(i, 1); return out; }
    var c = {};
    Object.keys(e).forEach(function (k) { c[k] = e[k]; });
    c.sweep = parts;
    out[i] = c;
    return out;
  }

  function pop(stack) {
    stack = Array.isArray(stack) ? stack : [];
    if (!stack.length) return { entry: null, stack: [] };
    return { entry: stack[stack.length - 1], stack: stack.slice(0, -1) };
  }

  // take is pop for one entry, by id (a toast's own undo): the entry
  // and the stack without it, or no entry and the stack as it was. It
  // never falls back to another entry.
  function take(stack, id) {
    stack = Array.isArray(stack) ? stack : [];
    for (var i = stack.length - 1; i >= 0; i--) {
      if (stack[i] && stack[i].id === id) return { entry: stack[i], stack: stack.slice(0, i).concat(stack.slice(i + 1)) };
    }
    return { entry: null, stack: stack };
  }

  // parse reads a stored stack, dropping anything malformed.
  function parse(json) {
    var v;
    try { v = JSON.parse(json || '[]'); } catch (e) { return []; }
    if (!Array.isArray(v)) return [];
    return v.filter(function (e) {
      return e && typeof e.id === 'string' && /^[0-9a-f]{1,64}$/.test(e.id) && typeof e.action === 'string' &&
        (e.sweep === undefined || sweepParts(e.sweep) && (e.lost === undefined || lostAccounts(e.lost)));
    }).reduce(function (st, e) { return push(st, e); }, []);
  }

  function lostAccounts(v) {
    return Array.isArray(v) && v.length <= UNDO_CAP && v.every(function (a) { return typeof a === 'string' && a !== ''; });
  }

  // sweepParts: a sweep entry's parts, oldest first, each the server's
  // undo id for one account's trash or archive (action; a part stored
  // before there was a choice has none, and was an archive).
  function sweepParts(v) {
    return Array.isArray(v) && v.length > 0 && v.length <= UNDO_CAP && v.every(function (p) {
      return p && typeof p.id === 'string' && /^[0-9a-f]{1,64}$/.test(p.id) && typeof p.account === 'string' && p.account !== '' &&
        (p.action === undefined || p.action === 'archive' || p.action === 'trash');
    });
  }

  // removes says whether action takes a thread out of view: archive leaves
  // only the inbox's lists (Inbox, Later, Noise: tag:inbox cut by
  // attention); trash and spam are excluded from every other search
  // (exclude_tags), and their own views never get there (skip).
  var INBOX_VIEWS = { inbox: true, later: true, noise: true };
  function removes(action, view) {
    if (action === 'trash') return view !== 'trash';
    if (action === 'spam') return view !== 'spam';
    if (action === 'archive') return typeof view === 'string' && Object.prototype.hasOwnProperty.call(INBOX_VIEWS, view);
    return false;
  }

  // skip is why action must not be sent from view ('' to send it): trash in
  // trash or spam in spam changes nothing. Either from the other's view is
  // a move (the server's trash takes spam off, and spam trash, so one of
  // inbox/spam/trash holds, as lieer needs) on the desk; the phone's page
  // still refuses it. view is a list's data-view or a thread's data-in.
  function skip(action, view, phone) {
    if (action === 'trash') {
      if (view === 'trash') return 'Already in trash';
      if (view === 'spam' && phone) return 'Spam can\'t be trashed here; Gmail deletes it after 30 days';
    }
    if (action === 'spam') {
      if (view === 'spam') return 'Already in spam';
      if (view === 'trash' && phone) return 'Trash can\'t be marked spam here';
    }
    return '';
  }

  // sameIds says whether a and b (space-separated strings or arrays of
  // escaped ids) name the same messages.
  function sameIds(a, b) {
    function set(x) {
      var o = Object.create(null); // keyed by Message-ID: "__proto__" is an id too
      splitIds(Array.isArray(x) ? x.join(' ') : x).forEach(function (id) { o[decodeId(id)] = true; });
      return o;
    }
    var sa = set(a), sb = set(b);
    var ka = Object.keys(sa), kb = Object.keys(sb);
    return ka.length === kb.length && ka.every(function (k) { return sb[k] === true; });
  }

  // uncertainLine is what the page says when a write failed and may have
  // partly applied (tag.go uncertain): it is never retried, and the
  // panes are fetched again.
  function uncertainLine(what) {
    return what + ' may have partly applied; the list is refreshed.';
  }

  // NOTHING_LEFT: an undo found every message it would restore changed
  // since, and restored none.
  var NOTHING_LEFT = 'Nothing left to undo there: that mail has changed since.';

  // retryAfter reads a Retry-After header in seconds, bounded.
  function retryAfter(v) {
    var n = parseInt(v, 10);
    if (!(n >= 0)) n = 2;
    return Math.min(n, 10) * 1000;
  }

  // ---- split pane (SPEC.md Layout) ----------------------------------------

  // The window's widths, in the app font's ch (tube.js measures it; CSS
  // media queries would measure ch in the browser's default font). Every
  // layout threshold is here.
  // SPLIT_CH is the panes' width (the window less the tube) at which the
  // list and the thread sit side by side. TUBE_CH and TUBE_FOLD_CH are the
  // tube's widths, open and folded to its icons (tube.js hands them to
  // app.css as --tube-w and --tube-fold-w). LIST_MIN_CH: a single pane
  // narrower than this with the tube open folds the tube.
  var SPLIT_CH = 140;
  var TUBE_CH = 18;
  var TUBE_FOLD_CH = 7;
  var LIST_MIN_CH = 100;

  // layout decides the window at width ch: {split, stack, fold}. A
  // portrait window (taller than wide) stacks its split: the thread beside
  // the list would be a narrow strip off to the right, so it goes below a
  // short list instead, where the window has height to spare. Stacked, the
  // panes are the window's whole width, so it needs only a list's
  // (LIST_MIN_CH beside the open tube); narrower, one pane, folded. The
  // landscape split outranks the tube's labels: it folds the tube before
  // it gives up the split. A single pane folds it when the list would be
  // narrower than LIST_MIN_CH. So, landscape, open widths:
  // split from SPLIT_CH + TUBE_CH (158), split folded from SPLIT_CH +
  // TUBE_FOLD_CH (147), one pane from LIST_MIN_CH + TUBE_CH (118), folded
  // below that. It depends on the window's shape alone, never on whether a
  // thread is open, so opening one never moves the tube.
  function layout(ch, portrait) {
    var list = ch - TUBE_CH >= LIST_MIN_CH;
    if (portrait) return { split: list, stack: list, fold: !list };
    if (ch - TUBE_CH >= SPLIT_CH) return { split: true, stack: false, fold: false };
    if (ch - TUBE_FOLD_CH >= SPLIT_CH) return { split: true, stack: false, fold: true };
    return { split: false, stack: false, fold: !list };
  }

  // The index views' paths (server.go); search keeps its ?q=.
  var LIST_PATHS = { '/': true, '/starred': true, '/sent': true, '/spam': true, '/trash': true, '/all': true, '/later': true, '/noise': true, '/search': true };

  // pathKind says what a URL names: 'thread' (/t/<account>/<thread>),
  // 'list' (an index view), or null (compose, reply, anything else).
  function pathKind(url) {
    var path = String(url || '').split(/[?#]/)[0];
    if (/^\/t\/[^/]+\/[^/]+$/.test(path)) return 'thread';
    return Object.prototype.hasOwnProperty.call(LIST_PATHS, path) ? 'list' : null;
  }

  // listURL vets a remembered list (sessionStorage) before it is fetched
  // or made a link: a same-origin index view, else the inbox. No
  // backslash or control character in the path: a URL parser drops a tab
  // or newline and reads \ as /, so "/\t/x" and "/\x" are other hosts.
  // The query is the search's own text, kept as it came (a pasted URL
  // keeps a literal backslash in location.search). The whole must also
  // resolve, against any origin (LIST_BASE stands in for the page's), to
  // that same origin and an index path.
  var LIST_BASE = 'https://pneu.invalid';
  function listURL(v) {
    if (typeof v !== 'string' || v.charAt(0) !== '/' || v.charAt(1) === '/') return '/';
    if (/[\u0000-\u001f\u007f\\]/.test(v.split(/[?#]/)[0]) || pathKind(v) !== 'list') return '/';
    var u;
    try { u = new URL(v, LIST_BASE); } catch (e) { return '/'; }
    return u.origin === LIST_BASE && pathKind(u.pathname) === 'list' ? v : '/';
  }

  // fromURL is v where a value is only a place to go back to: a list
  // listURL passes as it came, or exactly the phone's local inbox
  // (shell.js), which nothing on the desk names; else null. listURL stays
  // the test for a list fetched into the page.
  var SHELL_PATH = '/phone/app/';
  function fromURL(v) {
    return typeof v === 'string' && (v === SHELL_PATH || listURL(v) === v) ? v : null;
  }

  // threadPath is v when it is exactly a thread path as the server makes
  // one, else null: the thread route's account (config.ValidName) and
  // thread id (read.go threadIDRE), nothing before, between or after them
  // (no query, fragment, encoding or dot segment). The rule is the one
  // phone-worker.js holds a notification's path to (target). A page
  // navigates to a path from storage or history.state only through it.
  var THREAD_PATH = /^\/t\/[A-Za-z0-9][A-Za-z0-9._-]{0,31}\/[0-9a-f]{1,64}$/;
  function threadPath(v) {
    return typeof v === 'string' && THREAD_PATH.test(v) ? v : null;
  }

  // On the phone, a thread opened from a list keeps the threads under its
  // row (docs/phone-native.md "Archive opens the next thread"): FROM_MS is
  // how long the list's tap stays claimable (app.js claimOpened), NEXT_MAX
  // how many it names, NEXT_TRIES how many an archive tries before going
  // back to the list instead.
  var FROM_MS = 30000;
  var NEXT_MAX = 50;
  var NEXT_TRIES = 3;

  // nextPaths is next as a thread may keep it: an array's thread paths,
  // in order, each through threadPath, NEXT_MAX at most; anything else
  // is none.
  function nextPaths(v) {
    if (!Array.isArray(v)) return [];
    var out = [];
    for (var i = 0; i < v.length && out.length < NEXT_MAX; i++) {
      var p = threadPath(v[i]);
      if (p) out.push(p);
    }
    return out;
  }

  // nextCandidates are the paths an archive tries, in turn: next's first
  // NEXT_TRIES thread paths.
  function nextCandidates(next) { return nextPaths(next).slice(0, NEXT_TRIES); }

  // handoff is what the page leaves for the next thread it opens (app.js
  // FROM_KEY, as the list's tap does): the same list, that thread, now,
  // and the rest of next after it. null when list or path isn't one.
  function handoff(list, next, path, now) {
    var p = threadPath(path);
    if (!fromURL(list) || !p || typeof now !== 'number') return null;
    var all = nextPaths(next);
    var at = all.indexOf(p);
    return { list: list, thread: p, at: now, next: at < 0 ? [] : all.slice(at + 1) };
  }

  // advanceStep is what the phone's advance does as a next thread answers
  // 200 (app.js phoneLeft), from what holds at that moment ({undone,
  // moved, held, hidden}), the first that holds deciding: 'stop' when the
  // write's undo entry was taken back since, or the page no longer shows
  // the thread written (nothing more said, nowhere gone); 'stay' under a
  // finger, a sheet or a dialog (the thread stays, its toast and Undo
  // on it); 'list' when the page is hidden (opening a thread reads it,
  // and nothing is read in the background); else 'go'. Anything not
  // false is taken as holding.
  function advanceStep(s) {
    if (!s || s.undone !== false || s.moved !== false) return 'stop';
    if (s.held !== false) return 'stay';
    if (s.hidden !== false) return 'list';
    return 'go';
  }

  // historyOp is how showing next changes history from the current URL:
  // nothing when it is already there, pushState for an open (Enter, o, l,
  // Tab, a click), replaceState when the pane moves on by itself (the next
  // thread after a removal, the list's URL when the pane empties).
  function historyOp(current, next, push) {
    if (!next || next === current) return 'none';
    return push ? 'push' : 'replace';
  }

  // paneView is the list to show beside a thread loaded directly: the one
  // its history entry was shown beside (state.view, written by the split),
  // else the last list page this tab loaded; either vetted by listURL.
  function paneView(state, stored) {
    var v = state && typeof state.view === 'string' ? listURL(state.view) : '/';
    if (v !== '/' || (state && state.view === '/')) return v;
    return listURL(stored);
  }

  // refreshStale says a list refresh answered after something changed the
  // list it would replace: a key (cursor move, removal, undo) or a tag write
  // since it was sent, or a write still in flight. sent and now are
  // {lastKey, lastTag, inflight}.
  function refreshStale(sent, now) {
    return now.lastKey !== sent.lastKey || now.lastTag !== sent.lastTag || now.inflight > 0;
  }

  // restoreIndex is where a re-rendered list puts its cursor: the row for
  // want's thread (and account, when given) if it is still listed, else the
  // same index, clamped. rows are [{thread, account}]; -1 when empty.
  function restoreIndex(rows, want) {
    var n = rows ? rows.length : 0;
    if (!n) return -1;
    want = want || {};
    if (want.thread) {
      for (var i = 0; i < n; i++) {
        if (rows[i].thread === want.thread && (!want.account || rows[i].account === want.account)) return i;
      }
    }
    var j = parseInt(want.index, 10);
    if (!(j >= 0)) j = 0;
    return Math.min(j, n - 1);
  }

  // savedCursor is the cursor placement a list page stored in the tab
  // (thread, account, slot, as strings): the saved thread only with its
  // account, since two accounts' databases can hold the same thread id;
  // without one, the slot.
  function savedCursor(thread, account, slot) {
    var i = parseInt(slot, 10) || 0;
    return thread && account ? { thread: thread, account: account, index: i } : { index: i };
  }

  // cycle is the pane Tab (dir 1) or Shift+Tab (dir -1) hands the keys to
  // from active; with no active pane, the list.
  var PANES = ['list', 'thread'];
  function cycle(active, dir) {
    var i = PANES.indexOf(active);
    if (i < 0) return PANES[0];
    var n = PANES.length;
    return PANES[(((i + (dir < 0 ? -1 : 1)) % n) + n) % n];
  }

  // rgbHex formats 0-255 channels as #rrggbb (the frame's theme colors).
  function rgbHex(r, g, b) {
    return '#' + [r, g, b].map(function (x) {
      x = Math.max(0, Math.min(255, Math.round(Number(x) || 0)));
      return (x < 16 ? '0' : '') + x.toString(16);
    }).join('');
  }

  var LABELS = {
    archive: 'Archived', trash: 'Moved to trash', spam: 'Marked as spam', star: 'Starred',
    unstar: 'Unstarred', unread: 'Marked unread', read: 'Marked read',
  };

  function label(action) { return LABELS[action] || action; }

  var VERBS = {
    archive: 'Archive', trash: 'Trash', spam: 'Mark as spam', star: 'Star', unstar: 'Unstar', unread: 'Mark unread', read: 'Mark read',
  };

  function verb(action) { return VERBS[action] || action; }

  // ---- view generation (docs/client.md "Changes from other windows") -----
  // A label is {epoch, gen}: where a pane's render, a write or an event sits
  // in the server's view generation (view.go).

  // viewLabel reads one from a page's data-epoch/data-gen or an event; null
  // if it isn't one.
  function viewLabel(epoch, gen) {
    var g = typeof gen === 'number' ? gen : parseInt(gen, 10);
    if (typeof epoch !== 'string' || !epoch || !(g >= 0)) return null;
    return { epoch: epoch, gen: g };
  }

  // newMail counts the rows of now that new mail is in, before being the
  // same list's as a sync was asked for, each {key, ids, unread}: an
  // unread thread it didn't have, or an unread one with a message it
  // didn't have. full: the list goes on past its page, so threads it
  // didn't have under the last of those it did may only have moved up.
  function newMail(before, now, full) {
    var had = Object.create(null), last = -1, n = 0;
    before.forEach(function (r) {
      var ids = had[r.key] = Object.create(null);
      r.ids.forEach(function (id) { ids[id] = true; });
    });
    now.forEach(function (r, i) { if (had[r.key]) last = i; });
    now.forEach(function (r, i) {
      if (!r.unread) return;
      var was = had[r.key];
      if (was ? r.ids.some(function (id) { return !was[id]; }) : !full || i < last) n++;
    });
    return n;
  }

  // syncWords is the toast that answers a sync that was asked for: sick,
  // the accounts it failed on; changed, a pull brought something; fresh,
  // the new mail seen in the list (newMail). Something may have come that
  // this list doesn't show (to Later, a label): that is Updated, and No
  // new mail is said only of pulls that brought nothing at all.
  function syncWords(o) {
    var sick = o.sick || [];
    if (sick.length) return { text: sick[0] + ': sync failing' + (sick.length > 1 ? ' +' + (sick.length - 1) : ''), kind: 'error' };
    return { text: o.fresh > 0 ? o.fresh + ' new' : o.changed ? 'Updated' : 'No new mail', kind: '' };
  }

  // behind says a pane showing label must be fetched again to be at least
  // need (a hello, or an event that touched it). need is always of the
  // current epoch, so a label of another epoch is behind it.
  function behind(label, need) {
    if (!need) return false;
    if (!label || label.epoch !== need.epoch) return true;
    return label.gen < need.gen;
  }

  // advance: a pane at ev's previous gen that applied ev itself (its own
  // write) is now at ev's.
  function advance(label, ev) {
    if (label && label.epoch === ev.epoch && label.gen === ev.gen - 1) return { epoch: ev.epoch, gen: ev.gen };
    return label;
  }

  // predates says a thread fetched again, rendered at label, was rendered
  // before a write this page made on that thread succeeded at wrote: drawn,
  // it would put back what the write changed, and the write's own event is
  // skipped, so nothing would fetch it again. Of another epoch it is not:
  // the server restarted since, and the answer is what it holds now.
  function predates(label, wrote) {
    return !!(label && wrote && label.epoch === wrote.epoch && label.gen < wrote.gen);
  }

  // names says ev touches ref ({account, thread}); an event without
  // threads (a sync) may have touched anything.
  function names(ev, ref) {
    if (!ref) return false;
    var ts = ev && Array.isArray(ev.threads) ? ev.threads : [];
    if (!ts.length) return true;
    return ts.some(function (t) { return !!t && t.account === ref.account && t.thread === ref.thread; });
  }

  // threadPatch plans a re-fetched thread onto the one shown, the way a
  // Turbo morph would (app.js patchThread): each fetched message keeps
  // the shown node of the same id when its markup (sig) is unchanged, and
  // takes the fetched one otherwise. A kept node never moves, since moving
  // a frame reloads it: null if the kept ones would have to (their order
  // changed, or an id twice). olds, news: [{id, sig}]. One entry per news:
  // {old: its index in olds, or -1; keep}.
  function threadPatch(olds, news) {
    var at = Object.create(null);
    olds.forEach(function (o, i) { at[o.id] = i; });
    var last = -1, plan = [];
    for (var j = 0; j < news.length; j++) {
      var i = news[j].id in at ? at[news[j].id] : -1;
      var keep = i >= 0 && olds[i].sig === news[j].sig;
      if (keep) {
        if (i <= last) return null;
        last = i;
      }
      plan.push({ old: i, keep: keep });
    }
    return plan;
  }

  function appliedKey(epoch, gen) { return epoch + ' ' + gen; }

  // viewDecision is what a `view` event does to this window. w: id (this
  // page load's X-Pneu-Window), applied (appliedKey -> true for each write
  // whose successful response this page applied), pending (its writes in
  // flight), open ({account, thread} the thread pane shows or is opening,
  // or null). `from` only ever saves a refresh: the event is skipped only
  // if it is this window's own write, already applied. While writes are in
  // flight it is held and decided again once they settle (pending 0), so a
  // failed or lost write reconciles. Anything else reconciles: the list
  // reloads, and the open thread too if the event names it.
  // {act: 'skip'|'hold'|'reload', thread}.
  function viewDecision(ev, w) {
    if (ev.from && ev.from === w.id) {
      if (w.applied && w.applied[appliedKey(ev.epoch, ev.gen)]) return { act: 'skip', thread: false };
      if (w.pending > 0) return { act: 'hold', thread: false };
    }
    return { act: 'reload', thread: names(ev, w.open) };
  }

  // undoConflicts marks the undo entries whose thread another window (or
  // a send) wrote after them: z still undoes them, last writer wins, but
  // the toast says so. An entry of another epoch predates a restart and
  // can't be compared. Pure: a new stack.
  function undoConflicts(stack, ev, id) {
    stack = Array.isArray(stack) ? stack : [];
    if (!ev || ev.from === id || !Array.isArray(ev.threads) || !ev.threads.length) return stack;
    return stack.map(function (e) {
      if (e.conflict || e.epoch !== ev.epoch || !(ev.gen > e.gen) || !names(ev, e)) return e;
      var c = {};
      Object.keys(e).forEach(function (k) { c[k] = e[k]; });
      c.conflict = true;
      return c;
    });
  }

  // section is the part of a sectioned Inbox (docs/inbox.md, 2) a row is
  // in, by its data-attn: 'now', or 'today' for every other row.
  function section(attn) { return attn === 'now' ? 'now' : 'today'; }

  // homeBefore is where a row taken from a sectioned Inbox goes back:
  // before before, the row now in its slot (null: at the end), when that
  // row is in the row's own section. In the other one, a Now row goes
  // before the header that opens Today, and a Today row after it, so each
  // stays under its own. A row is put back only into the render it left
  // (putBack), so its section's header is still there.
  function homeBefore(before, attn) {
    if (!before || section(before.dataset.attn) === section(attn)) return before;
    var n;
    if (section(attn) === 'now') {
      for (n = before.previousElementSibling; n; n = n.previousElementSibling) if (n.classList.contains('sec')) return n;
      return before;
    }
    for (n = before.nextElementSibling; n; n = n.nextElementSibling) if (n.classList.contains('sec')) return n.nextElementSibling;
    return null;
  }

  // spanEnds is the newest and oldest of a page's rows' dates (RFC 3339):
  // the first and last row on a list by date, anywhere on a sectioned
  // Inbox, whose Now comes before Today whatever their dates.
  function spanEnds(isos) {
    var newest = null, oldest = null, hi = -Infinity, lo = Infinity;
    (isos || []).forEach(function (iso) {
      var t = Date.parse(iso);
      if (!(t === t)) return;
      if (t > hi) { hi = t; newest = iso; }
      if (t < lo) { lo = t; oldest = iso; }
    });
    return { newest: newest, oldest: oldest };
  }

  // putBack: an undone removal's row goes back in place only on the list
  // page it was taken from (now.url); on any other (the split paged on
  // since), the list is fetched again and the thread lands where the server
  // puts it. On a sectioned Inbox only into the render it left (now.render):
  // one fetched since may have dropped the header it sat under, and is
  // fetched again instead. Never beside a row of the same thread
  // (now.listed: a reply brought it back first).
  function putBack(held, now) {
    if (!held || !now || typeof held.url !== 'string' || held.url !== now.url || now.listed) return false;
    return !now.sectioned || held.render === now.render;
  }

  // undoOutcome is what a failed undo did to its entry (tag.go
  // undoGone/undoLater/undoDropped): 'gone' (nothing there; the page's copy
  // goes), 'later' (blocked for now; back on the stack for z to try again)
  // or 'dropped' (failed for good; the server let it go, so does the page,
  // and z reaches what was under it). An answer without one (a server
  // before it, the proxy's own failure) is 'gone' on a 409, else 'later'.
  function undoOutcome(status, undo) {
    if (undo === 'gone' || undo === 'later' || undo === 'dropped') return undo;
    return status === 409 ? 'gone' : 'later';
  }

  // stationsMoved: the hello says whether the tube has Later and Noise; a
  // page whose tube disagrees was drawn by another server process (a
  // restart that turned attention on or off) and reloads, once per epoch
  // (done is the epoch it last reloaded for), so a server and a hello
  // that disagree can't loop it.
  function stationsMoved(hello, hasStations, done) {
    if (!hello || typeof hello.stations !== 'boolean' || typeof hello.epoch !== 'string') return false;
    return hello.stations !== hasStations && done !== hello.epoch;
  }

  // writeArgs is the POST /tag opts for action from what the page
  // rendered: src is a list row's dataset (kind 'row': account, msgids,
  // threadIds) or a thread page's (kind 'thread': account, msgids, every
  // message it shows). Archive, trash, spam and unstar act on the whole
  // thread as rendered (a row's threadIds, a thread page's msgids), so a
  // search that matched one of two flagged messages still clears the
  // thread; star, unread and read on msgids, a row's matched messages.
  // null when a row doesn't carry its whole thread: never its matched ids
  // in its place. Desk and phone alike: one request, one undo, never a
  // thread.
  function writeArgs(action, src, kind) {
    var whole = action === 'archive' || action === 'trash' || action === 'spam' || action === 'unstar';
    var ids = whole && kind === 'row' ? src.threadIds : src.msgids;
    if (whole && !splitIds(ids).length) return null;
    return { account: src.account, ids: ids };
  }

  // tagArgs is what a page sends for action on src (writeArgs), held to
  // the cap (phone's or desk's), or {refuse: the sentence it says instead
  // of sending anything}.
  function tagArgs(action, src, kind, phone) {
    var w = writeArgs(action, src || {}, kind);
    if (!w) return { refuse: NO_THREAD_IDS };
    var c = phone ? phoneTag(w) : deskTag(w);
    return c || { refuse: phone ? TOO_MANY : TOO_MANY_DESK };
  }

  var NO_THREAD_IDS = 'This row doesn\u2019t list its thread\u2019s messages: reload the page and try again.';

  // What the page says instead of sending a write past the server's cap
  // (capTag): the phone's sends the user to the desk.
  var TOO_MANY = 'Too many messages for the phone: do this at the desk.';
  var TOO_MANY_DESK = 'Too many messages for one action: 5,000 is the most.';

  // capTag is opts as a page sends them: the account and the ids, nothing
  // else; null when the ids are more than one request takes (max), and the
  // page sends nothing (one action is one request, one undo).
  function capTag(opts, max) {
    var ids = splitIds(Array.isArray(opts.ids) ? opts.ids.join(' ') : opts.ids);
    if (ids.length > max) return null;
    return { account: opts.account, ids: ids };
  }

  function phoneTag(opts) { return capTag(opts, MAX_IDS); }
  function deskTag(opts) { return capTag(opts, DESK_MAX_IDS); }

  // ---- The sweep (docs/inbox.md, 5) ---------------------------------------
  // Later and Noise only: Noise's trashes every row the page drew; Later's
  // clears it, each row to its usual Trash or Archive. One ordinary write
  // per account and action, one after the other, each with the ids its
  // rows were drawn with: never a thread, nothing from another page, and
  // every rule a single trash or archive has.

  var SWEEP_VIEWS = { later: true, noise: true };
  function sweeps(view) { return typeof view === 'string' && Object.prototype.hasOwnProperty.call(SWEEP_VIEWS, view); }

  // sweepAction is what the sweep does with one row of view: on Noise,
  // Trash; on Later the row's usual (data-usual, the server's word), but a
  // starred row is one he keeps, so Archive, and anything but the
  // server's trash is Archive, which loses nothing.
  function sweepAction(view, usual, flagged) {
    if (view === 'noise') return 'trash';
    return usual === 'trash' && !flagged ? 'trash' : 'archive';
  }

  // The sweep's words by what it does: every row to Trash, every row to
  // Archive, or some of each (clear).
  var SWEEP_WORDS = {
    trash: { label: 'Trash all', verb: 'trash', past: 'trashed', busy: 'Trashing all\u2026', undid: 'trash all' },
    archive: { label: 'Archive all', verb: 'archive', past: 'archived', busy: 'Archiving all\u2026', undid: 'archive all' },
    clear: { label: 'Clear', verb: 'clear', past: 'cleared', busy: 'Clearing\u2026', undid: 'trash and archive' },
  };
  function sweepKind(actions) {
    var t = actions.indexOf('trash') >= 0, a = actions.some(function (x) { return x !== 'trash'; });
    return t && a ? 'clear' : t ? 'trash' : 'archive';
  }
  function sweepWords(actions) { return SWEEP_WORDS[sweepKind(actions || [])]; }

  // sweepButton is what the phone's button says for rows ({action}, as
  // sweepAction gave them): when they all go one way, Trash all or Archive
  // all and that one's icon; when they part, Clear, the split beside it
  // ("18 to Trash · 5 to Archive") and the icon of the more.
  function sweepButton(rows) {
    var n = { trash: 0, archive: 0 };
    (rows || []).forEach(function (r) { n[r && r.action === 'trash' ? 'trash' : 'archive']++; });
    if (n.trash && n.archive) {
      return { label: 'Clear', split: count(n.trash) + ' to Trash \u00b7 ' + count(n.archive) + ' to Archive', icon: n.trash >= n.archive ? 'trash' : 'archive' };
    }
    return n.trash ? { label: 'Trash all', split: '', icon: 'trash' } : { label: 'Archive all', split: '', icon: 'archive' };
  }

  function count(n) { return Number(n).toLocaleString('en-US'); }

  // ago is an age (ms) in words, the one rule for every page: short on the
  // desk, whose column is narrow, and whole words on the phone (words),
  // where VoiceOver reads them.
  function ago(ms, words) {
    var m = Math.floor(ms / 60000), h = Math.floor(m / 60);
    var say = function (n, short, unit) { return n + (words ? ' ' + unit + (n === 1 ? '' : 's') : short) + ' ago'; };
    if (m < 1) return 'just now';
    if (m < 60) return say(m, 'm', 'minute');
    if (h < 48) return say(h, 'h', 'hour');
    return say(Math.floor(h / 24), 'd', 'day');
  }
  function threads(n) { return count(n) + (n === 1 ? ' thread' : ' threads'); }

  // sweepPlan is the writes for rows (the page's, in order: {account,
  // threadIds, action}, an action other than trash being archive): one
  // per account and action, in the order they first appear, each with
  // every id its rows carry, once, and its rows' indexes. Or {refuse},
  // and nothing is sent: a row without its thread's ids, a write past the
  // cap (the phone's or the desk's), checked for every one first, or more
  // writes than the server's undo ring holds, whose oldest it would
  // forget before the sweep's undo could reach them. words: sweepWords.
  function sweepPlan(rows, phone) {
    var max = phone ? MAX_IDS : DESK_MAX_IDS;
    var by = Object.create(null), order = [];
    for (var i = 0; i < (rows || []).length; i++) {
      var r = rows[i] || {}, ids = splitIds(r.threadIds);
      if (!ids.length || typeof r.account !== 'string' || !r.account) return { refuse: NO_THREAD_IDS };
      var action = r.action === 'trash' ? 'trash' : 'archive';
      var key = action + ' ' + r.account;
      var g = by[key];
      if (!g) {
        g = by[key] = { account: r.account, action: action, ids: [], threads: 0, rows: [], seen: Object.create(null) };
        order.push(key);
      }
      g.threads++;
      g.rows.push(i);
      ids.forEach(function (id) {
        var k = decodeId(id);
        if (g.seen[k] !== true) { g.seen[k] = true; g.ids.push(id); }
      });
    }
    var words = sweepWords(order.map(function (k) { return by[k].action; }));
    var mixed = words === SWEEP_WORDS.clear;
    var over = order.filter(function (k) { return by[k].ids.length > max; });
    if (over.length) {
      return { refuse: 'Too many messages to ' + words.verb + ' at once: ' + over.map(function (k) {
        return count(by[k].ids.length) + (mixed ? ' to ' + by[k].action : '') + ' in ' + by[k].account;
      }).join(', ') + ', and ' + count(max) + (mixed ? ' is the most for one account\u2019s trash or archive. ' : ' an account is the most. ') +
        words.label.split(' ')[0] + ' in smaller pieces.' };
    }
    if (order.length > UNDO_CAP) {
      return { refuse: 'Too many ' + (mixed ? 'writes' : 'accounts') + ' to ' + words.verb + ' at once: ' + count(order.length) + ', and ' + UNDO_CAP +
        ' is the most one undo can take back. ' + words.label.split(' ')[0] + ' in smaller pieces.' };
    }
    return { words: words, groups: order.map(function (k) { var g = by[k]; return { account: g.account, action: g.action, ids: g.ids, threads: g.threads, rows: g.rows }; }) };
  }

  // writeOutcome is what a failed write is known to have done: 'failed'
  // when the server (or the page, or a client daemon that never sent it)
  // refused it and nothing was written; 'unknown' when no answer came, or
  // the server said it may have partly applied. Never sent again either way.
  function writeOutcome(err) {
    if (!err) return 'unknown';
    if (err.plain || err.link === 'not-sent') return 'failed';
    if (err.uncertain || err.link === 'unknown') return 'unknown';
    return typeof err.status === 'number' && err.status >= 400 ? 'failed' : 'unknown';
  }

  function accountsOf(list) { return list.map(function (x) { return x.account; }).join(', '); }
  function whys(list) { return list.map(function (x) { return x.why ? x.account + ': ' + x.why : x.account; }).join('; '); }
  function sentence(parts) {
    var s = parts.join(' · ');
    return s.charAt(0).toUpperCase() + s.slice(1);
  }

  // sweepLine is what the page says when a sweep has ended, an outcome a
  // write in the plan's order ({account, action, outcome, threads, why};
  // no action is archive): done (with its undo), unchanged (the server had
  // nothing left to do), failed (refused, nothing written: why) or unknown
  // (no answer, or the server couldn't say). Trash's and Archive's are
  // each named, so the line says the split. It claims no more than it
  // knows.
  function sweepLine(results) {
    results = (results || []).filter(function (r) { return r && /^(done|unchanged|failed|unknown)$/.test(r.outcome); });
    var acts = [];
    results.forEach(function (r) { var a = actOf(r); if (acts.indexOf(a) < 0) acts.push(a); });
    var of = function (o, a) { return results.filter(function (r) { return r.outcome === o && actOf(r) === a; }); };
    var others = results.some(function (r) { return r.outcome !== 'done'; });
    var out = [], bare = !others && acts.length > 1; // a clean split fits a phone's toast by its counts alone
    acts.forEach(function (a) {
      var d = of('done', a), n = 0;
      d.forEach(function (x) { n += x.threads; });
      if (d.length) out.push(SWEEP_WORDS[a].past + ' ' + (bare ? n : threads(n)) + (others ? ' in ' + accountsOf(d) : ''));
    });
    acts.forEach(function (a) { var u = of('unchanged', a); if (u.length) out.push('nothing to ' + SWEEP_WORDS[a].verb + ' in ' + accountsOf(u)); });
    acts.forEach(function (a) { var f = of('failed', a); if (f.length) out.push('not ' + SWEEP_WORDS[a].past + ' in ' + whys(f)); });
    acts.forEach(function (a) { var k = of('unknown', a); if (k.length) out.push('may have been ' + SWEEP_WORDS[a].past + ' in ' + accountsOf(k)); });
    return out.length ? sentence(out) : 'Nothing to ' + sweepWords(acts).verb;
  }

  function actOf(r) { return r && r.action === 'trash' ? 'trash' : 'archive'; }

  // sweepUndoLine is what a sweep's undo says, an outcome a part in the
  // order tried ({account, action, outcome, why, again}): done (restored),
  // failed (refused, nothing written; again: it stays on the stack for
  // another undo), spent (its mail changed since, left as it is) or
  // unknown; and lost, the accounts whose writes the server's ring has
  // forgotten since, which no undo can reach.
  function sweepUndoLine(results, lost) {
    results = (results || []).filter(Boolean);
    var by = { done: [], failed: [], spent: [], unknown: [] };
    results.forEach(function (r) { if (by[r.outcome]) by[r.outcome].push(r); });
    lost = Array.isArray(lost) ? lost : [];
    var out = [];
    var others = by.failed.length + by.spent.length + by.unknown.length + lost.length;
    if (by.done.length) out.push('undid ' + sweepWords(results.map(actOf)).undid + (others ? ' in ' + accountsOf(by.done) : ''));
    ['trash', 'archive'].forEach(function (a) {
      var f = by.failed.filter(function (r) { return actOf(r) === a; });
      if (f.length) out.push('still ' + SWEEP_WORDS[a].past + ' in ' + whys(f));
    });
    if (by.spent.length) out.push(accountsOf(by.spent) + ' changed since, left as it is');
    if (by.unknown.length) out.push('may have been restored in ' + accountsOf(by.unknown));
    if (lost.length) out.push('too long ago to undo in ' + lost.join(', '));
    if (by.failed.some(function (r) { return r.again; })) out.push('undo again to retry');
    return out.length ? sentence(out) : 'Nothing to undo';
  }

  // spacedLine is what the phone says when the server held its sync off
  // (PhoneSyncGap): it synced a moment ago, and may again in wait seconds.
  function spacedLine(wait) {
    var n = Math.max(1, Math.ceil(Number(wait) || 1));
    return 'Synced a moment ago. Again in ' + n + (n === 1 ? ' second.' : ' seconds.');
  }

  // PULL_REFRESH spaces a first download's refreshes, which show mail as
  // it lands, newest first.
  var PULL_REFRESH = 20000;

  // pullRefresh decides whether account view a, an `account` event at
  // now, refreshes the list, last being when one last did: {refresh,
  // last}. The document's first hello (first set) sets the clock and
  // never refreshes: the page was just drawn, and a reload a first hello
  // caused would draw a page whose first hello did it again. A later
  // hello, a stream reconnecting, is an event like any other, so a page
  // that reconnects often still refreshes on time.
  function pullRefresh(a, first, now, last) {
    if (!a || a.state !== 'pulling' || !a.progress || a.progress.phase !== 'content') return { refresh: false, last: last };
    if (first) return { refresh: false, last: now };
    if (now - last > PULL_REFRESH || now < last) return { refresh: true, last: now };
    return { refresh: false, last: last };
  }

  var T = {
    writeArgs: writeArgs, tagArgs: tagArgs, count: count, ago: ago, TOO_MANY: TOO_MANY, TOO_MANY_DESK: TOO_MANY_DESK, NO_THREAD_IDS: NO_THREAD_IDS,
    phoneTag: phoneTag, deskTag: deskTag, spacedLine: spacedLine,
    PULL_REFRESH: PULL_REFRESH, pullRefresh: pullRefresh,
    UNDO_CAP: UNDO_CAP, MAX_IDS: MAX_IDS, DESK_MAX_IDS: DESK_MAX_IDS, undoOutcome: undoOutcome, body: body, splitIds: splitIds, decodeId: decodeId,
    nextIndex: nextIndex, push: push, pop: pop, take: take, parse: parse, removes: removes, skip: skip,
    sameIds: sameIds, uncertainLine: uncertainLine, NOTHING_LEFT: NOTHING_LEFT,
    retryAfter: retryAfter, label: label, verb: verb,
    SPLIT_CH: SPLIT_CH, TUBE_CH: TUBE_CH, TUBE_FOLD_CH: TUBE_FOLD_CH, LIST_MIN_CH: LIST_MIN_CH, layout: layout, pathKind: pathKind, listURL: listURL, SHELL_PATH: SHELL_PATH, fromURL: fromURL, historyOp: historyOp,
    threadPath: threadPath, FROM_MS: FROM_MS, NEXT_MAX: NEXT_MAX, NEXT_TRIES: NEXT_TRIES, nextPaths: nextPaths, nextCandidates: nextCandidates, handoff: handoff, advanceStep: advanceStep, restoreIndex: restoreIndex, savedCursor: savedCursor,
    paneView: paneView, refreshStale: refreshStale, rgbHex: rgbHex, cycle: cycle,
    viewLabel: viewLabel, behind: behind, advance: advance, predates: predates, names: names, appliedKey: appliedKey,
    viewDecision: viewDecision, undoConflicts: undoConflicts, threadPatch: threadPatch,
    putBack: putBack, stationsMoved: stationsMoved, section: section, homeBefore: homeBefore, spanEnds: spanEnds,
    sweeps: sweeps, sweepAction: sweepAction, sweepWords: sweepWords, sweepButton: sweepButton, sweepPlan: sweepPlan, sweepLine: sweepLine, sweepUndoLine: sweepUndoLine, sweepParts: sweepParts,
    sweepDrop: sweepDrop, writeOutcome: writeOutcome, newMail: newMail, syncWords: syncWords,
  };
  if (typeof module === 'object' && module.exports) module.exports = T;
  else (root.Pneu = root.Pneu || {}).triage = T;
})(this);
