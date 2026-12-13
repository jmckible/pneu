// link.js — the pure half of client mode's link in the page: the status
// line's link-down state, the toast a failed mutation's Pneu-Link outcome
// gets, and the details panel's rows (docs/client.md). No DOM, no fetch;
// app.js wires these up and web/link.test.js runs them under node --test.
// On a server there is no link (hello carries none), and every function
// here says nothing.
(function (root) {
  'use strict';

  // The daemon's link states and reason codes (internal/link): local codes,
  // never the server's words.
  var REASONS = {
    starting: 'connecting',
    'tailscale-down': 'Tailscale is off on this machine',
    'node-offline': '{s} is offline',
    'node-mismatch': "{s}'s address belongs to another machine",
    refused: "{s} is up but pneu isn't answering",
    'pin-mismatch': "{s}'s identity changed; not connecting",
    'not-paired': "{s} doesn't know this machine",
    protocol: 'this machine and {s} run different versions',
  };

  function serverName(link) {
    return link && typeof link.server === 'string' && link.server ? link.server : 'the server';
  }

  // valid: a link view as the daemon sends it (hello's link, SSE `link`).
  function valid(link) {
    return !!link && typeof link === 'object' && (link.state === 'up' || link.state === 'down' || link.state === 'starting');
  }

  // lineState is the status line's state while the link is down: the
  // line's highest priority. null when up, starting, or on a server.
  function lineState(link) {
    if (!valid(link) || link.state !== 'down') return null;
    return { state: 'link', text: "Can't reach " + serverName(link) + ' · retrying' };
  }

  // outcome is a failed answer's Pneu-Link (header, or the JSON's `link`):
  // 'not-sent', 'unknown', or '' (the server answered, or a server).
  function outcome(headers, data) {
    var v = headers && typeof headers.get === 'function' ? headers.get('Pneu-Link') : null;
    if (!v && data && typeof data === 'object') v = data.link;
    return v === 'not-sent' || v === 'unknown' ? v : '';
  }

  // failText is the toast for a mutation that didn't reach the server
  // (safe to press again) or whose outcome is unknown (the next hello's
  // generation shows the truth). null for anything else.
  function failText(out, link) {
    var s = serverName(link);
    if (out === 'not-sent') return 'Not sent: can\'t reach ' + s + '.';
    if (out === 'unknown') return s + " didn't answer; checking when it's back.";
    return null;
  }

  // reasonText words a reason code for the details.
  function reasonText(reason, link) {
    var t = Object.prototype.hasOwnProperty.call(REASONS, reason) ? REASONS[reason] : String(reason || 'unknown');
    return t.replace('{s}', serverName(link));
  }

  function rev(r) {
    return typeof r === 'string' && /^[0-9a-f]{40}$/.test(r) ? r.slice(0, 12) : 'unknown';
  }

  // update is the link's version nudge state (the daemon's local enum,
  // compared), or '' for none.
  function update(link) {
    if (!valid(link) || !link.update || typeof link.update !== 'object') return '';
    var st = link.update.state;
    return st === 'client-older' || st === 'server-older' || st === 'different' ? st : '';
  }

  // nudge is the status line's muted tail while a version nudge stands:
  // 'Update available', or '' (none, or a server).
  function nudge(link) {
    return update(link) ? 'Update available' : '';
  }

  // updateText words the nudge for the details, naming the bar-menu item
  // that acts on it; null for none.
  function updateText(link) {
    var s = serverName(link);
    switch (update(link)) {
      case 'client-older': return 'this machine runs an older pneu · Update pneu (bar menu)';
      case 'server-older': return s + ' runs an older pneu · Update ' + s + ' (bar menu)';
      case 'different': return 'the builds differ · Update pneu (bar menu)';
    }
    return null;
  }

  // details are the details panel's link rows, [label, text] each; none on
  // a server.
  function details(link) {
    if (!valid(link)) return [];
    var s = serverName(link);
    var state = link.state === 'up' ? 'connected' : link.state === 'starting' ? 'connecting' : reasonText(link.reason, link);
    var rows = [[s, state + (link.since ? ' since ' + link.since : '')]];
    var r = link.revision || {};
    rows.push(['this build', rev(r.client)]);
    rows.push([s + "'s build", rev(r.server)]);
    var u = updateText(link);
    if (u) rows.push(['update', u]);
    return rows;
  }

  // reachText is a failed read's words (the unsubscribe preview, say),
  // where "not sent" would mean nothing: null for anything but a link
  // outcome.
  function reachText(out, link) {
    if (out !== 'not-sent' && out !== 'unknown') return null;
    return "Can't reach " + serverName(link) + '.';
  }

  // workerLine is the status line while a service worker was found on
  // the origin (both modes; docs/client.md R4), or on the phone one that
  // isn't its own (docs/phone.md, "The service worker"): app.js or
  // notify.js has asked to unregister it, and whatever it served may
  // still be running, so the line holds until the window is reset, on
  // the phone from the server's terminal. w is unregisterAll's outcome,
  // {removed, failed}; null for none found. One that wasn't removed is
  // said as such.
  function workerLine(w, phone) {
    var removed = w && w.removed > 0 ? w.removed : 0, failed = w && w.failed > 0 ? w.failed : 0;
    if (!removed && !failed) return null;
    var where = phone ? 'this app' : 'this window';
    var fix = phone ? 'pneu phone reset at the server' : 'Reset window data (bar menu)';
    if (failed) return { state: 'worker', text: 'A service worker on ' + where + " couldn't be removed · " + fix };
    return { state: 'worker', text: 'A service worker was removed from ' + where + ' · ' + fix };
  }

  // unregisterAll asks each registration to unregister, one at a time,
  // and resolves with how many said they were removed and how many
  // refused (false) or failed: never a removal it didn't see.
  function unregisterAll(regs) {
    var out = { removed: 0, failed: 0 };
    return (regs || []).reduce(function (p, r) {
      return p.then(function () {
        return new Promise(function (resolve) { resolve(r.unregister()); }).then(function (ok) {
          if (ok === true) out.removed++;
          else out.failed++;
        }, function () { out.failed++; });
      });
    }, Promise.resolve()).then(function () { return out; });
  }

  // accountWord is an account name as a suggested command may show it:
  // the name when it has config.ValidName's plain shape (every name does,
  // on either side), else the placeholder <account>.
  var NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/;
  function accountWord(name) {
    return typeof name === 'string' && NAME_RE.test(name) ? name : '<account>';
  }

  // reauthHelp is a reauth account line's words on a client, where the
  // page can't run the consent: it waits on the server's lieer, and the
  // server answers this page's Reconnect with 409 reauth-on-server.
  // `pneu account auth` in a terminal here runs it on the server over SSH
  // and opens Google in this machine's browser (docs/client.md, step 8).
  // {lead, command, tail}, the command to show as code; null on a server.
  function reauthHelp(name, link) {
    if (!valid(link)) return null;
    return {
      lead: 'Gmail access expired or was revoked. Run ',
      command: 'pneu account auth ' + accountWord(name),
      tail: ' in a terminal on this machine (it runs on ' + serverName(link) + ' over SSH and opens Google here), or Fix with agent in the bar menu.',
    };
  }

  // remoteName is the server's name on a client (the SSH target it was
  // paired with), for the words that say a command runs there; null on a
  // server.
  function remoteName(link) {
    return valid(link) ? serverName(link) : null;
  }

  // reauthRefused reports whether a failed Reconnect is the server's
  // 409 reauth-on-server.
  function reauthRefused(err) {
    return !!err && err.status === 409 && err.message === 'reauth-on-server';
  }

  var api = { remoteName: remoteName, reauthHelp: reauthHelp, reauthRefused: reauthRefused, nudge: nudge, updateText: updateText, accountWord: accountWord, lineState: lineState, outcome: outcome, failText: failText, reachText: reachText, reasonText: reasonText, details: details, workerLine: workerLine, unregisterAll: unregisterAll };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else (root.Pneu = root.Pneu || {}).link = api;
})(this);
