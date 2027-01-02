# A local inbox on the phone

Design, 2026-12-14. Step 0 is built and its first sitting on the iPhone
is in; 1a to 1c, the shell's routes, its worker and its check-in, are
built ("As built: 1a" to "As built: 1c"), and step 2 is: the server's
snapshot ("As built: 2a") and the shell's copy of it and its list
("As built: 2b"). The shell now keeps Inbox's first page on the phone
and draws it before the network answers; nothing in it acts on mail
yet, and a row opens the online thread (step 3). The running phone still follows [the phone design](phone.md) and
[its working rules](agents/phone.md). This changes the phone alone: the
desk, the peer link, lieer, notmuch and attention stay as they are.

## Why

A Home Screen launch today paints nothing of pneu until the network has
answered: the tunnel wakes, TCP, whois and TLS, then a `no-store` page the
server renders, about four round trips on a path that has gone idle. The
launch image covers the wait and doesn't shorten it. A native mail app
feels instant because it paints the copy it holds and reconciles after.
The phone holds no copy, by two rules chosen on purpose: no worker that
answers requests (docs/phone.md, "The service worker"), and nothing of
mail kept on the device. A local inbox changes both, so it is decided
here before it is built.

The goal: open pneu once online, force-quit it, and in airplane mode open
it again and scroll the last Inbox. With the server reachable but ten
seconds slow, the same. No network result gates the first rows.

## Decisions

Jordan's, each taken as recommended, 2026-12-14.

1. **Mail at rest on the phone.** The first page of Inbox (senders,
   subjects, snippets, dates, attention) stays on the phone between
   launches. Decided: yes, that page only; no bodies, no parts, no other
   view.
2. **How long it stays.** `pneu phone remove` stops a phone connecting; it
   can't reach one to erase it, and a refusal before TLS looks like an
   outage. So the copy needs an end of its own. Decided: the shell deletes
   a copy it hasn't checked with the server in 7 days. That is a privacy
   aid, not a wall against someone holding the unlocked phone.
3. **The phone's list is drawn by script.** The shell holds no mail, so it
   draws rows from data, and that is a second list renderer beside
   `list.html`. Decided: accepted, and once the local list is the default
   the phone's online list is drawn by the same script, so the phone has
   one renderer and the desk keeps its templates.
4. **The trial replaces the icon.** A Home Screen app keeps its own
   cookies, and one node is one phone record (`internal/phone/store.go`),
   so an icon at the new address means pairing again and confirming
   notifications again, and the old icon stops working; going back is the
   same in reverse. Decided: accepted. Step 0 carries the iPhone's
   unknowns on invented rows before any of that.

## Step 0: the launch lab

Built: `internal/phonelab`, run by `scripts/phonelab`. One list of
invented rows opened three ways, each page timing its own load and
reporting it. It shares nothing with the app: no mail, no pairing, no
cookie, none of `internal/web`.

| Page | What it is | What it answers |
|---|---|---|
| `/online/` | a `no-store` page the server renders | today's shape, on this tunnel |
| `/local/` | a shell a worker serves from Cache Storage, rows from IndexedDB, refreshed from `/data/rows.json` | whether a local launch works on iOS, and how fast |
| `/swr/` | the online page under `stale-while-revalidate` | whether the browser's own cache can do it with no worker |

The worker (`static/worker.js`) is the design below in small: the script
carries the hash of every file it may serve, installs a version whole or
not at all, checks each file against its hash every time it serves it,
and answers nothing but the launch navigation and the shell's files.

**Running it.** Two terminals, and the phone on the tailnet:

    scripts/phonelab -trace
    tailscale serve --https=8443 7399

`tailscale serve` prints the address; open it in Safari on the phone. It
serves in the foreground and Ctrl-C leaves nothing configured. The reason
pneu itself doesn't use it (identity would be a header on loopback)
doesn't apply to invented rows with no identity. While it runs, any device
the tailnet's rules admit can read the invented rows. The address is this
machine's name on another port, and a cookie ignores the port: the lab
writes down no header's value but the three `Sec-Fetch` words and the
`Service-Worker` word its trace names, and the one cookie it sets is its own constant, `__Host-lab`,
there so the trace can say which of iOS's requests carry a Strict
cookie.

Add each of the three pages to the Home Screen from Safari (Share, Add to
Home Screen). Each icon is its own app. Every load shows its numbers at
the top of the page and sends them to the lab's terminal and to
`~/.local/state/pneu-phonelab/results.jsonl` (`-trace`'s requests go to
`trace.log` beside it); a launch with no network sends at the next one
that has it. `note wifi cold` at the lab's
terminal marks the file between runs.

**The runs.** "Cold" is: swipe the app away in the app switcher, wait ten
seconds, tap the icon.

1. *Today's shape.* `lab online`, cold, three times on Wi-Fi and three on
   cellular. Separately, screen-record one cold launch of the real pneu
   on each, for its total from tap to rows.
2. *Local.* `lab local`: open it once, then cold three times on Wi-Fi and
   three on cellular. Screen-record one, since the page can't time what
   comes before its own start.
3. *No network.* Airplane mode, cold launch of `lab local`. Rows, and
   "Can't reach the server", or a blank page?
4. *A slow server.* Type `hang` at the lab, cold launch `lab local`, then
   `ok`. The rows should be there at once and the status line change
   when the answer comes.
5. *A change at the desk.* `bump`, then launch: the first row's subject
   changes in place.
6. *An update.* `shell`, then launch twice: which launch says shell 2?
   Then `shell bad`, launch twice: it must stay on shell 2 and keep
   working. `-trace` shows when the phone asks for `/local/worker.js`.
7. *Leaving the directory.* In `lab local`, tap "Open a thread". Does
   Safari's bar appear?
8. *The browser's cache.* `lab swr`: open it, swipe away, wait a minute,
   cold launch. "A copy the browser kept", or "Rendered by the server
   just now"? Again in airplane mode.
9. *Keeping.* Next morning, airplane mode, cold launch `lab local`: is
   the copy still there?
10. *Erasing.* Airplane mode, "Erase this phone's copy", swipe away,
    launch: it must say it needs a connection.

**What each result decides.**

| Result | Then |
|---|---|
| `lab local` cold is no faster to rows than `lab online` (starting WebKit is the whole wait) | Stop. Nothing below is worth its cost; defer the head scripts and flush the head early, and keep the launch image. |
| Run 3 is blank, or the worker doesn't control a launch from the icon | The worker design is dead on iOS. Only run 8 can save a local launch. |
| Run 8 paints the kept copy | A cached start page is possible with no worker. Weigh it: far less to build, but the copy is a whole page the app can't validate, expire or erase offline. |
| Run 7 shows Safari's bar | The shell can't sit in a directory with threads outside it; it needs a manifest whose scope is the origin, tested the same way. |
| Run 6: the new shell arrives a launch late, or never without the page asking | The check-in below must ask for the update itself, and a fix's reach is "the launch after the next online one". |
| Run 9 loses the copy | Storage isn't durable enough to lean on; say so in the app and stop short of anything beyond the first page. |

**On the desk** (headless Chromium, loopback, 2026-12-14; not an iPhone's
numbers). Every case above that a desktop can run passes: the worker
controls the second load, rows come from the copy and are painted about
40 ms after the navigation starts with every file re-hashed on the way,
a hung server holds nothing back, a version with one wrong file is
refused and the old one keeps launching, the server gone leaves the
shell and the copy, the offline launch is reported later, and erase
removes rows, shell and worker. Three things it showed:

- Chromium asks for the worker script itself about two seconds after
  each load, besides the page's own `update()`. Whether iOS does is run
  6's question.
- Chromium does not serve a navigation stale under
  `stale-while-revalidate`: the second load of `/swr/` waited for the
  server. WebKit may differ; run 8 says.
- On a fast network the server's rows can arrive before IndexedDB has
  opened. The page draws whichever comes first and never lets the copy
  overwrite the server's.

**On the iPhone, first sitting** (2026-12-14, runs 1 to 3, 7 and 8; the
phone's own clock, milliseconds from the navigation's start, so nothing
before WebKit starts is in them).

| Launch | Request leaves | First byte | Rows | Painted |
|---|---|---|---|---|
| `lab online`, Wi-Fi (3) | 3 to 9 | 17 to 78 | 33 to 113 | 48 to 147 |
| `lab online`, cellular (3) | 115 to 144 | 192 to 212 | 223 to 254 | 242 to 282 |
| `lab online`, after five idle minutes (1) | 15355 | 15365 | 15432 | |
| `lab local`, Wi-Fi (3) | | | 37 to 48 | 59 to 74 |
| `lab local`, cellular (3) | | | 32 to 43 | 51 to 61 |
| `lab local`, airplane mode (1) | | | 37 | 56 |
| `lab swr`, the kept copy, 56 s old (1) | | | 28 | 75 |

- **A local launch works on iOS, both ways.** The worker controlled
  every launch from the icon and painted the phone's copy in airplane
  mode. The browser's cache did the same with no worker: WebKit painted
  the kept page and asked the server for a new one behind it, which
  Chromium does not do for a navigation.
- **On a path that is awake the network costs little:** nothing to speak
  of on Wi-Fi, about 200 ms on cellular. The real list page adds little
  of its own (on fixture mail in desk Chromium, first paint 24 to 32 ms
  after a 7 ms answer, 84 ms with the processor slowed four times; a
  notmuch call on the real databases is 5 ms). So the wait that feels
  slow is not there.
- **It is before the request leaves the phone.** One launch after five
  idle minutes waited 15.4 s to send its request, and the server
  answered in 10 ms. One sample, its cause not established (the phone
  had changed networks minutes before). A local launch doesn't wait on
  it; nothing the server does can shorten it.
- **Run 7: leaving the directory leaves the app.** With no manifest, a
  page outside the icon's directory opens under Safari's bar. A shell at
  `/phone/app/` with threads at `/t/` needs a manifest whose scope is
  the origin, untested.
- **iOS checks the worker script itself,** about a second after each
  launch, besides the page's `update()`.
- **WebKit asks the server for the launch page alongside the worker** on
  some launches (3 of 8, most likely when the worker isn't yet running):
  the server sees a GET for the shell's URL, and which answer the page
  was given isn't known. A hung server is the test of it (run 4).

**Second sitting** (2026-12-14: the cached page pressed harder, and a
hung server).

| Launch | Rows |
|---|---|
| `lab swr`, six and a half idle minutes after its last load | 11036, the request leaving at 10978: not the kept copy |
| `lab swr`, a minute after the page refreshed its copy | 326, from the server |
| `lab swr`, by a link inside the app | 175, from the server |
| `lab swr`, the server hung | blank for 24 s, until `ok` |
| `lab swr`, airplane mode | rows (seen on the phone; its record not yet sent) |
| `lab local`, the server hung | 108, painted 126; the refresh landed 10 s on |
| `lab local`, during the first sitting's 15 s stall | 466 |

- **The browser's cache is not a launch path.** With the server
  reachable it painted the kept copy in one launch of six, in the first
  sitting, and never again:
  not after its own background refresh had rewritten the copy, not
  after the page had, and not with the server hung, where the screen
  stayed blank. It did paint offline. Why the one time differs isn't
  established; the likeliest reading is that WebKit serves stale only a
  copy a navigation stored. A launch can't rest on that. The decision
  table's third row is closed.
- **The worker is.** Rows in about 110 ms with the server hung, 37 ms
  in airplane mode, and 466 ms at the very moment `lab online`, tapped
  six seconds earlier, was waiting out its 15 s.
- **The idle wait is real and repeats.** Two launches after five or
  more idle minutes, two waits before the request left the phone: 15.4 s
  and 11.0 s. Still few samples and no cause; run 5 of the list below
  gathers more, and whether the real app shows the same is the owner's
  to say.

**Third sitting** (2026-12-14: the manifest, an update, erasing).

- **A manifest keeps a thread inside the app.** With the local page
  linking one (`start_url` in the worker's directory, `scope` the
  origin) and the icon added again, the page outside the directory
  opened with no Safari bar, and the worker still answered the launch
  in airplane mode (rows at 51 and 59 ms). iOS asks for the manifest at
  every launch that has a network, and launches without it when it
  can't.
- **An update arrives one launch late, and a bad one never.** After
  `shell`, the first launch ran shell 1 and installed 2 behind it; the
  second ran 2. After `shell bad`, three launches stayed on 2, each
  refusing the version with the wrong file.
- **Erase removed everything, the shell included,** so the launch after
  it had no worker and nothing to say: a blank screen until the server
  answered. Run 10's "it must say it needs a connection" was wrong
  about the lab as built. The design below now separates the two
  (erasing the copy keeps the shell; a reset removes both).
- **A third long wait, 13.6 s, with no idle time before it:** the
  launch after erasing, just after airplane mode went off. The server
  saw a first request 0.8 s in and answered at once; the phone never
  got the answer and asked again at 13.6 s. With the 15.4 s and 11.0 s
  waits that reads as the tunnel losing packets for some seconds after
  it wakes or changes network, and TCP's retries stretching that to ten
  or fifteen. tailscaled here shows the phone on a relay with no direct
  path when idle. Not established, and not this design's to fix: a
  local launch hides the wait for the first screen and not for the
  first tap after it. It deserves its own look.

**The next morning** (2026-12-15: run 9, and the trace's `sw=` word).

- **The copy is kept overnight.** In airplane mode at 08:30 `lab local`
  opened from the phone with every row, the copy 22 h 18 min old: rows
  at 142 ms, painted at 157. The shell's files and the worker were kept
  with it. The first launch online after it had rows at 266 ms and the
  server's answer at 296, with no long wait.
- **It didn't sit untouched for all of that.** With the lab off, iOS
  loaded the page four times by itself, at 13:32, 13:50, 19:03 and
  22:38, each hidden and never painted; the owner had not opened it.
  Each was within 20 seconds of the real pneu's phone connecting, on the
  same host name and another port; why isn't established. The longest
  stretch with no load was the last, 9 h 52 min. So a night is shown,
  and a whole idle day, or the 7 days a copy may live, is not.
- **A Home Screen page can be loaded with nobody looking.** The shell
  already holds its check-in until it is first shown ("As built: 1c"),
  so such a load asks for no mail.
- **iOS's own check of the worker script carries `Service-Worker:
  script`** and the Strict cookie, and no `Sec-Fetch` field (one
  request, 0.9 s after the page's own).

**What it means.** Step 0 says go, for the worker design below. The
lab is finished (2026-12-15) and its icons can go; the idle wait was
left at the samples above, its cause unknown, the owner's choice.

Another came out of building 1b, and is settled: iOS's own check of a
worker script, a second after each launch, comes without
`Sec-Fetch-Site`, so the phone listener refused it, and an update
reached a phone only when the page or the worker asked. The owner
allowed it on 2026-12-15, as a repair path that needs nothing of ours to
run: `phoneWorkerCheck` (phone.go) lets a request past the site check
when it has no `Sec-Fetch-Site` field at all and passed `WorkerGate` as
a worker fetch, so a GET of exactly one of the two worker paths with one
`Service-Worker: script`. The host, the node and the session's cookie
are still needed, a field that is there is judged as everywhere, an
empty one included, and no other route gains anything
(`TestPhoneWorkerCheck`). The design still relies on the page's and the
worker's own calls; that iOS installs what its check finds is for the
device, at step 4.

## The design

Reviewed once by Codex, 2026-12-14, before any code; its twelve findings
are folded in below and listed after it.

**Where it lives.** A shell at `/phone/app/` with its own worker,
`/phone/app/worker.js`, scoped to that directory. `/` stays online and
outside it: pairing, recovery and today's reader. A redirect from `/`
would put the network back on the launch path. No root worker. WebKit
sometimes asks the server for the launch page alongside the worker, so
the server's own answer for that URL, to a paired phone, is the same
mail-free shell under ordinary page admission.

**The manifest.** The shell links a web app manifest, `start_url` the
shell and `scope` the origin, or a thread opens under Safari's bar. The
icon is added in Safari, which has no session, so what Safari is shown at
the shell's URL is the pairing page, and that page links the manifest,
the icon and the launch images. iOS asks for the manifest at every
launch, and that request passes ordinary admission: measured on the lab
(2026-12-14), it carries `Sec-Fetch-Site: same-origin`, mode `cors`,
destination `manifest`, and a Strict cookie. So at launch the manifest
is an ordinary authenticated route and the two-route rule in
docs/agents/phone.md stands. Adding the icon makes no request of its
own: Safari uses the manifest the page had already fetched, which came
`same-origin` like any other, with whatever cookies the page had. In
Safari that is no session, so the manifest's route is a `Pairing` one
like the icon's, fixed public bytes, and it needs no Home Screen
exemption: the two-route rule in docs/agents/phone.md stands. The
pairing page's policy (`phone-pair`, `default-src 'none'`) gains
`manifest-src 'self'` to link it. iOS's own check of the worker script,
a second after launch, comes with the cookie and no `Sec-Fetch` field
at all, and is admitted since 2026-12-15 ("What it means"); the page's
`update()` carries them, and is the one the design relies on.

One more thing that run showed: the new icon's first request carried a
cookie set in Safari a few seconds before. iOS seeds a Home Screen app's
cookies from Safari's when the icon is added, and nothing else (the
worker and the stored rows were not carried over). docs/phone.md's "the
new Home Screen app has its own cookies" is true of every icon made so
far only because pairing was done in the app. A phone paired in Safari
would hand its session to the icon, and keep a copy in the daily
browser; pairing stays in the app.

(2026-12-21, docs/phone.md "As built: pairing by QR": pairing is now
done in the browser the QR code opens, and that seeding is what carries
it into the icon. Continue sets no session there, only a one-time
handoff cookie, which the new icon is seeded with and exchanges for the
session from the Home Screen app alone; the browser never holds the
session. The seeding was measured from Safari only: whether iOS seeds an
icon added from Chrome, or another browser, is unmeasured.)

**What is trusted.** The worker script, and the server's own answers
over TLS as today. Cache Storage and IndexedDB are open to any script in
the origin, so one bad script would otherwise write a shell that
outlives every fix, which is the reason the no-worker rule exists.

- The script carries the SHA-256 and type of each file it may answer
  with. It installs a version only when every file, fetched past the
  HTTP cache, matches; it re-hashes a file each time it serves it and
  sends it with headers of its own, never the cache's.
- An asset's URL names its hash. The worker never answers one with
  bytes that don't match the name, from its cache or from the network,
  so a document of one version can't run another's script. A new
  version takes over at once, and the page reloads itself when its
  controller changes (never under a finger), so a fix reaches an open
  app and versions don't mix.
- It answers the exact launch navigation (GET, top-level, a document,
  no query) and the shell's files. For anything else it returns before
  `respondWith` and never reads a body: mail and mutations go to the
  server as if there were no worker.
- The script is `no-store`, registered with `updateViaCache: 'none'`,
  under a policy of its own that lets it connect to its origin and
  nothing else. `WorkerGate` answers `Service-Worker: script` for two
  exact paths; `notify.js` allows exactly the two script and scope
  pairs in every slot and removes anything else; the push worker and
  its policy don't change.
- A worker can't see where a navigation came from, so the shell does
  the part of admission the server did: it shows the copy only as the
  Home Screen app (`navigator.standalone`) with no referrer or its own
  origin's, and reads nothing from the URL's fragment. Otherwise it
  shows nothing local and does nothing: the document's static fallback,
  a link to `/`, stands, and the user's tap is what reaches the server,
  which admits or refuses it as today. Never a redirect by script: the
  worker answered that launch without the server seeing it, so sending
  it on to `/` would turn a cross-site navigation into a same-origin one,
  and the tap is what keeps Strict meaning something
  (docs/agents/phone.md).

**The copy.** One IndexedDB database, never deleted, only written in
transactions. It holds the snapshot's bytes as the server sent them,
when they were last proved current, and an erase generation. Every
writer reads the generation when it starts and compares it inside its
transaction, so a late answer or a second window can't put back what an
erase removed. Erasing is one transaction: remove the rows, advance the
generation. The phone's own "erase this phone's copy" does that and
keeps the shell, which holds no mail, so the next launch can say it has
nothing saved and needs a connection.

**The check-in.** One authenticated, `no-store` GET the shell makes on
every launch after it has painted, on every return, and with each
stream hello. Its answer is a versioned JSON object, and only a
well-formed one is acted on. (As built in 1c: `GET /phone/checkin`, a
`Pairing` route so that "no session" is said in words; the shell's own
number is `SHELL_NUMBER` in shell.js; the reset number is a mark, a
string the shell only compares, and the mark it records lives in the
copy's database, `pneu-local`, store `meta`, key `reset`.)

| Answer | The shell |
|---|---|
| current, with the SHA-256 of the snapshot the server would send now, the reset number and the oldest shell version it supports | compares all three (below) |
| no session, said in so many words | removes the copy and the shell, goes to `/` to pair |
| 404, and a 404 for the worker script too, both from pneu (`Pneu-Instance`) | a rollback: removes the copy and the shell, unregisters, goes to `/` |
| anything else: no answer, a redirect, another status, a body it can't parse | nothing is removed; the copy stays for reading and nothing can be acted on |

- **The hash.** The stored bytes hash to it: the copy is the server's
  and current, and its 7 days start again. They don't: fetch the
  snapshot. This is what a label alone couldn't give: page script can
  write the store, labels included, but it can't make the server vouch
  for rows it invented.
- **The reset number.** `pneu phone reset` advances a number kept for
  the phone's pairing (as built, a count in the daemon's resets.json,
  answered as a mark that names the pairing). A shell that sees a number other than the one it
  recorded removes the copy, the shell and its worker and goes to `/`;
  a fresh shell records the number it first sees. Nothing is consumed:
  an interrupted cleanup, or WebKit's parallel request, leaves the
  number where it was and the next launch finishes the job. The reset
  an online navigation gets through `Clear-Site-Data` stays as it is.
- **The oldest supported shell.** A shell older than it retires as on a
  rollback. A version that can't install (a full disk, a broken
  download) otherwise leaves the old one serving for good.

A removal before TLS has no answer and looks like an outage: the copy
stays until its 7 days run out. A new pairing starts clean: completing
it arms `Clear-Site-Data` for storage as a reset does, and the first
page the new session navigates to carries it, through the writer. An account added or removed at the server changes the
snapshot's hash, and takes effect at the first contact, not before the
first paint.

**The snapshot.** One phone-only, authenticated, `no-store` GET outside
the worker's scope. The list's data comes out of `internal/web/read.go`
so the page and the snapshot share the merge, the attention order, the
folds and the account errors. It carries a schema version, the account
set, the view label taken before the query, sections and folds, and for
each row its display fields and the message ids the row was built from.
Strings, rows and total size are bounded. The page validates it on read
as on write and draws every field as text. A partial result is never
stored as complete: with an account failing, the last good copy stays,
with a warning.

**The row's fields** (from session `ios-design`, 2026-12-14; Jordan has
chosen its direction B, native, and nothing finer). Everything
`list.html` renders: the authors string as the server builds it, the
subject, the total (shown when over one), unread, flagged and attach as
booleans, the attention level and who set it, Why (kind, by, mine), the
row's section key with each section's name and icon key, and the folds
(view, name, authors, count, more). For actions and not shown: account,
thread URL, message ids, thread ids. Two more that `list.html` lacks:

- a snippet, the newest message's plain text with whitespace collapsed,
  at most 200 characters, and optional: Jordan hasn't confirmed
  snippets, so the renderer draws a row without one;
- the date as a timestamp, formatted in the shell to the short form
  `list.html` shows, because a server's "3:14 PM" is wrong in a copy
  kept for days.

Why goes on every sorted row, not only Later's and Noise's, and the
snapshot's own time is readable by the shell (the design's status line
is where the copy's age shows); both are proposed in that design and
undecided, and each would be a format change if left out. The shell's
rows keep `list.html`'s names (`li.sec[data-sec]`; `li.row` with
`.unread`, `.flagged`, `.attach` and `data-attn`, holding `.authors`,
`.subject`, `.count`, `.date`, `.why` and `.snip`; `nav.fold > a` with
`.nm`, `.who`, `.n`), so the mock stylesheets in
`docs/mockups/phone-native/` carry over, and the list is styled once,
in the shell. The thread page, the sheets, the toast and the attention
chooser stay that session's, outside the shell.

**The look** is docs/phone-native.md (the design Jordan chose,
2026-12-14), and the list's part of it is the shell's to draw: the
view's name as a large title, the sync line under it (where the copy's
age shows), a small centred title once scrolled, three floating controls
at the bottom, Now as cards each with its why-line, Today a plain list,
and an empty inbox that is the mark, then Later and Noise, with no line
of text. His rulings since: iOS's white and true black for grounds, and
type that follows the phone's Text Size. Swipe to archive and pull to
sync wait for this list. The online list (`list.html`) gets the new
type and colours and none of that chrome: it would be built twice, and
once thrown away when the shell draws the online list too.

The shell can't link `app.css` (its files are named by hash and its
policy is `default-src 'none'`), so what both documents need is a file
both link. The first is `web/static/phone-tokens.css`, the phone's type
and colour tokens on `:root[data-phone]` plus the one root rule that
makes `rem` follow Text Size (`font: -apple-system-body`, under
`@supports`), declarations only, written by the session building the
look and served here as a third shell file. The shell's `<html>` and
`<body>` both carry `data-phone`, and nothing else sets a size on the
root. Text is sized from the file's `--t-*` and `--lh-*` tokens, a
typing field `max(16px, var(--t-body))`; a floating control takes
`--glass`, `--blur` and `--float-shadow` and never a literal blur, so
it goes solid under Reduce Transparency with no rule of the shell's. The row sheet, the toast and the attention
chooser, which the list needs at step 3, are kept by that session in
blocks that select on their own class names, so they can move to a
second shared file then. A page transition to a thread needs
`@view-transition { navigation: auto }` in both documents, so the
shell's stylesheet carries it once it opens one.

The look landed on main on 2026-12-14 (d569fa5), `phone-tokens.css` with
it, so the shell can take the file as its third from then on.
docs/phone-native.md "As built" lists what the list still needs from the
shell. Three things the online pages now do that the shell's list has to
match when it opens a thread (step 3):

- A transition back to a list is typed a pop only when the list
  revealed is the URL the thread recorded as opened from (`pneu:pop`,
  `{at, list}`), so the shell's list URL must be what the tap stored as
  `list`, through `tri.listURL`. app.css's phone block has the rules:
  `main` is named `page`, and the bar, the strip and the toast are
  named parts that don't animate.
- A row's tap stores `next` (the thread paths under the tapped row,
  `tri.nextPaths`) beside `list` and `thread`, each through
  `tri.threadPath` (`pneu:from`). A shell that opens threads writes the
  same record, or archiving from a thread goes back to the list and not
  on to the next thread.
- The sheet's, the toast's and the chooser's rules are one block each
  in app.css (`dialog.sheet`, `#status`, `dialog#attn`, under
  `body[data-phone]`), each headed by a comment, ready to move to the
  second shared file.

**Reconciling.** `resume.js` keeps its one stream. The local rows wait on
nothing. Each hello and each view event is a check-in; a hash that
differs fetches a new snapshot, and one that moves during the fetch
fetches again. A late answer never replaces a newer copy, and rows
aren't redrawn under a finger, as today.

**Actions.** A row can be acted on only when its snapshot was fetched in
this page load or proved by hash in it. From there the phone's list
behaves as today's page does: a sheet sends the ids its row was drawn
with, one action one request, and the server's rules (`readOnly`, the
500 ids) are unchanged. A stored copy that hasn't been proved is for
reading; its sheet says it is checking. A thread opens in today's online
reader; offline, the row says it needs a connection.

**The 7 days.** Counted from the last check-in that proved the copy,
stored with it in the same transaction, and checked before paint and on
every return. A copy past it, or dated in the future, is erased unread.
It runs only when the app does: a phone that is never opened again
keeps its copy until iOS reclaims it.

**Not in the trial.** Bodies and parts on the phone, other views, writes
made offline, sending, background refresh. A cache of opened threads
comes only after its own review of the body format and of mark-read:
fetching ahead must never mark a message read.

**From the review.** Taken: the shell's own admission check (1); the
server vouching for the copy by hash before anything acts on it (2); a
clean start at pairing, and saying plainly that an account change can't
beat the first paint (3); the reset as a number that isn't consumed (4);
erase as a generation every writer checks (5); assets named by hash and
a reload on a new controller (6); the oldest supported shell (7);
explicit, versioned check-in answers and a rollback that needs two
404s (9); two exact worker identities (10); the manifest on the pairing
page and its admission measured first (11); the 7 days tied to a proved
copy (12). Not taken: a server-side precondition on `/tag` for
freshness (8). `/tag` already acts only on the ids a row was drawn with,
so an old row can't reach mail the user wasn't shown, and today's page
has the same property with a dead stream; the hole was a row nobody
vouched for, which the hash closes. And where the review asked for a
signature over the snapshot, the check-in's hash does the same job with
no key to keep.

## Build order

In a git worktree off main: two other sessions share the checkout
(`ios-design`, the phone's look, and `trackers`, the image proxy's `/img`
routes), and both were told what this touches (2026-12-14). Each piece
is one implementer's brief, verified once, with one Codex pass after it;
1a and 1c touch a listener's admission, so a second pass is allowed
there. Codex declines to assess admission, the worker gate and the
policy classes, twice asked on 1a, as vulnerability discovery: those
areas go to an independent reviewer briefed with the contract and the
diff and told to probe by test, and Codex gets the rest.

**1a. The shell's routes.** `/phone/app/` (the mail-free shell to a
session, the pairing page without one), `/phone/app/worker.js`, the
manifest (a `Pairing` route, public bytes), the shell's script and
stylesheet named by hash (`static.go`). Route-table entries with their
flags, policy classes for the shell and for its worker (`policy.go`: the
worker's is `default-src 'none'; connect-src 'self'`; `phone-pair` gains
`manifest-src 'self'`), `WorkerGate` answering `Service-Worker: script`
for two exact paths, `Checker` and `TestListenerRoutes` extended, and
the pairing page linking the manifest. No mail, no store, no worker
logic yet: the route serves a shell that says so.

**1b. The worker and the shell page.** The worker from the lab's
(`internal/phonelab/static/worker.js`), with the review's changes: an
asset is answered only with bytes matching the hash its URL names, from
cache or network; the page reloads on a new controller. The shell page:
the shell's own admission check, and a line saying whether pneu is
installed on the phone. The copy's store and "erase this phone's copy" moved to step
2: nothing writes a copy until the snapshot exists, so a store built now
would need an invented row format. A shell
file is a table entry and a line in `shellFiles`; `phone-tokens.css` is
the third when it exists, and until then the shell uses system colours. `notify.js`
and app.js's tripwire allow exactly the two script and scope pairs. A
test reads the shipped worker as `TestPhoneWorkerScript` reads the push
one (no `importScripts`, no request outside its manifest answered), and
the corpus's worker load covers both in both engines.

**1c. The check-in.** Its route and versioned answers, the reset number
kept for the phone's pairing (advanced by `pneu phone reset` beside the
`Clear-Site-Data` it arms today; as built, the daemon's resets.json),
the oldest supported shell, `Clear-Site-Data` for storage armed when
pairing completes, and the shell acting on each answer. Rollback
is tested against a build without the routes.

**2. The snapshot.** The shared list data out of `read.go`, the route,
its hash in the check-in, compared with the page's output on the same
fixtures. The copy's store with its erase generation ("The copy") and
"erase this phone's copy", moved here from 1b: the snapshot is the first
thing to write into it. Its row fields are listed under "The design"; the shell's list is the
first place `ios-design`'s look lands.

**3. Reconciling and actions,** with the list's chrome, the row sheet,
the toast and the chooser from docs/phone-native.md, swipe to archive
and pull to sync.

**4. The owner's iPhone,** on a new icon: pair in the app, confirm
notifications, live with it. `docs/agents/phone.md` is rewritten with
1a to 1c, as each rule becomes true.

## Step 3: the contract

Written 2026-12-15, before any code. Three pieces, each one brief: **3a**
the stream, reconciling and the row's actions; **3b** the handoff to a
thread and Back, and the list's floating controls; **3c** swipe to
archive and pull to sync. No new route but the entries for the shell's
own files, no policy class changed, no change to the snapshot, the
check-in or the copy's format.

### One set of scripts and rules (3a)

The sheet, the toast and the chooser are the online pages' own, moved to
files both documents link, never written twice:

- **Scripts.** `triage.js`, `touch.js`, `attn.js` and `resume.js` become
  shell files as they are (`shellFiles`, `static: true`, as
  phone-tokens.css is), but for this. touch.js reads sessionStorage and
  listens for `pagereveal` as it loads; on the shell's document (a fixed
  attribute on its root) it does neither until an admitted shell.js
  starts it. `attn.js` needs three things of actions.js (`Arming`,
  `dialogKey`, `field` with what it calls): they move to
  `web/static/dialog.js`, which attn.js and actions.js both take them
  from, so each exists once. The shell never loads actions.js or app.js.
  Its icons are the whole `phone-icons` set.
- **Styles.** app.css's phone blocks for `dialog.sheet`, `#status` and
  `dialog#attn` move whole to `web/static/phone-sheets.css`, linked by
  the phone's pages and the shell. What the shell lacks from app.css's
  unscoped rules for those names comes with them, under
  `body[data-phone]`. The desk's pages are the same but for the one new
  script.
- **The shell's own** new code is `web/static/shell-act.js`: the stream,
  the writes, the toast, the sheet's and the chooser's wiring; in 3b the
  handoff and the controls; in 3c the gestures. shell.js keeps admission,
  policing, the check-in, the copy and retiring, and hands shell-act.js a
  small object at `show` (what is drawn, whether it is vouched for,
  `checkIn`, the holds). An admitted launch alone starts any of it.
- The text-only rule covers shell-act.js as it does the other two: no
  markup sink, no URL or style property but the ones its test pins by
  name.

### Vouched for (3a)

"As built: 2b" says a row acts only while `data-copy` is `proved`. That
would refuse the second archive of a run: the first write changes the
server's hash, and until the new snapshot lands the rows are `stored`. So
the rule is the design's own ("Actions"): a row acts when its snapshot is
**vouched for**: its bytes fetched, or their sum answered by a check-in,
by a refresh whose check-in went out since the page last came to the
front. Going hidden ends it, so a return acts on nothing until the server has spoken
again (a reset, a removed account). `data-copy` and the line keep their
meaning. It is a property of the bytes drawn: new bytes start without it
unless they were fetched or matched. A partial snapshot so fetched
counts. Once an Erase or a retire has begun, nothing acts for the
rest of the load. An Erase removes the phone's copy; it doesn't take back
what the user already did to mail. So at its first tap (the question's
Erase) an open sheet and the chooser close, and nothing new can be asked
for but the Undo on the toast.

A row that can't act, and why, in this order: an Erase begun ("This
phone's copy was erased: reopen pneu to act on mail."); the server's
answer since the page came to the front a partial that isn't drawn, a
complete copy staying ("The server couldn't read <accounts>, so this list
isn't checked."); not vouched for
("Checking with the server…" while a check-in is out, else "Not checked
with the server: it needs a connection."); heavy (`tri.TOO_MANY`, as the
online list says). Its sheet opens with that line and no items, and when
the same bytes become vouched for under an open sheet, a new sheet with
the items takes its place, its arming fresh (a press that went down
before it was drawn picks nothing).

### Writes (3a)

- The sheet is `touch.rowActions` with view `inbox`; each item sends
  what the online list sends, through `tri.tagArgs(act, {account,
  threadIds, msgids}, 'row', true)`: `msgids` the row's `ids`,
  `threadIds` its `ids` and `rest`, each id `encodeURIComponent`ed.
  Never `thread`. What it acts on is taken when the sheet opens; if that
  row is no longer drawn with those ids at the pick, nothing is sent and
  it says the list changed.
- One write at a time, in the order asked, an Undo in its turn, one
  action one request, each ended within 40 seconds, `locked`'s second
  try and the wait before it included. `locked` (503) is
  sent again once after its Retry-After, and nothing else is ever sent
  again. No `X-Pneu-Window`: the page's own view event is a check-in like
  any other. Once a retire has begun, what hasn't been sent isn't. An
  Erase stops none of them: what was asked for before it is still sent,
  and the toast's Undo still works. But from its first tap no toast says
  mail's words: the one on screen becomes the action's words alone, and
  later outcomes say the same.
- The body says the outcome, not the status (tag.go `failed`,
  `uncertain`, `undoFail`; correct.go). *Done*: pneu's `ok`; with no `id`
  (nothing changed) the toast has no Undo. *Refused*: pneu's JSON with any
  other `error` (a clean failure is a 500, attention unavailable a 503,
  a first pull, attention off or an expired rule token a 409): nothing was
  written, the mark ends and the toast is the server's words. *Unknown*:
  `uncertain`, no answer, or one that isn't pneu's JSON: the mark ends,
  the toast says it may have been applied. Every outcome ends in a
  check-in, which is also how a lost session is learnt.
- Attention is `attn.js`'s chooser with the ident app.js builds for a
  row, posting `/attention` and `/attention/rule` as app.js does. It is
  offered only on a row with an `attn`.

### What the page shows between a write and the server's word (3a)

A list of **marks** kept in memory over the snapshot drawn, never in the
copy, whose bytes stay the server's. A mark is a row of those bytes
(account, thread) and what a write does to it: gone, or a flag. The rows
drawn are the snapshot's with the marks applied in order (a pure function
in shell-list.js, so sections, headers, the empty state and the minute's
dates all follow from the rows left).

- A mark goes on at the pick, before the request. It ends at once when its
  write is refused, unknown or undone.
- **A refresh that overlapped a write adopts nothing.** It notes, as its
  check-in goes out, how many writes have been asked for and ended. If
  one was out then, or either count has moved when its bytes would be
  stored, drawn, matched or set waiting, it does none of these and another
  check-in is owed. (Its retire answers are still obeyed.) So bytes that
  are adopted include every write and undo before them, and adopting them
  ends every mark, in one step with drawing them: no late snapshot brings
  an archived row back or takes an undone one away, and a mark never
  covers a reply its write didn't touch.
- Bytes waiting under a hold are dropped, and a check-in owed, when a
  write is asked for meanwhile.
- From the first write asked for until a refresh that overlapped none is
  adopted, no record read from the store is drawn unless it is the bytes
  drawn, marks or none: an undo ends its mark, and the bytes stored
  between the two still lack the row. A copy on its way into the store as
  a write is asked for is aborted. A record read from the store ends no
  mark. Another window's erase ends this, as it takes the rows and their
  marks: what is stored after it is drawn. A partial that isn't drawn
  (2b: a complete copy stays) ends none.
- The removed row closes its gap (200ms, none under Reduce Motion), and a
  section's last row its heading with it (docs/phone-native.md "Ruled",
  2027-01-01), then the rows are redrawn. Nothing is redrawn while the page **holds**: a
  finger down, a sheet, the chooser, search or the erase question open, a
  row leaving, a swipe or a pull under way. A redraw owed is remembered
  apart from bytes waiting, and done when the last hold ends: after the
  pick or the choice that ended it has run (`touch.sheet` calls `closed`
  before `pick`), and with every hold looked at again after the store's
  generation is read. A row leaving and a gesture end by a timer or a
  hidden page if nothing else ends them.
- The last write to end asks for a check-in one quiet second later,
  whether or not its view event came.

### Undo and the toast (3a)

(Since 2027-01-01 `toast.js`, a shell file the online pages share, draws
it: docs/phone-native.md "The toast folds".)

- The toast is `#status` with touch.js's `doneText`, ten seconds, its
  Undo its own entry's by id, never the newest, sent as `undo` with that
  id. Undo waits its turn behind writes still out.
- The entries are the tab's one stack (`pneu:undo` as app.js names it,
  through `tri.push` and `tri.take`), so an Undo carried from a thread
  works here and one made here works there; with storage refused, the
  page's own copy of the entry serves. No `id`, no Undo.
- An Undo that worked ends its write's mark, which brings the row back
  when the bytes drawn still have it; else the next snapshot does. One
  that restored nothing (`spent`, or attention's `kept` and `ruleKept`)
  says so in the online page's words, and the check-in draws the truth:
  the shell never rebuilds a row of its own. The outcomes are
  `tri.undoOutcome`'s.
- A view event marking the entry's thread written elsewhere says so as
  the online toast does (`tri.undoConflicts`), at once: only one that may
  be the write now out's own waits, for that write's end.
- A reload for a new worker takes the toast's Undo along (`pneu:flash`:
  its id, its time and the action's words, never the subject), and only
  once its entry is read back from the tab.
- A toast handed over by a thread (`pneu:flash`) is taken and shown on
  load and on a return, with the time it has left.

### The stream (3a)

`resume.js`'s, one at a time, over `/events`, opened after the first
frame. A launch and a return check in at once, as since 1c; the stream's
hello then asks for another through the one flight, as its trailing
repeat when the first is still out, because a change between the first's
answer and the hello would otherwise be missed. Whatever asks before a
check-in has gone out (a hello, the two events of one return) is that
check-in. iOS loads the page in the background,
hidden and never painted ("The next morning"), so nothing here happens on
a load alone: a page that hasn't been shown opens no stream, asks for no
sync, takes no toast in hand, sets no flag and restores no scroll. Each `view` event asks too, once 500ms have
passed without another (3 seconds at most), so a sync that lands twenty
messages is not twenty builds. The launch's and the return's quiet
`/sync` is resume.js's `syncer` under the same storage key as the online
pages. Retiring closes the stream, and every callback, timer and owed
retry of it does nothing from then on. The server caches nothing: a warm
check-in is one notmuch command an account.

### Storage (3a, 3b)

sessionStorage, which ends with the app, holds only the keys the online
pages already share: the undo stack, the toast in hand, the last sync's
time, and in 3b the tap's handoff, the thread's pop record and the
shell's own flag. No mail's words are put there by the shell. localStorage,
the copy's database and the caches gain nothing. Retiring removes those
keys.

### To a thread and Back (3b)

- `tri.listURL` doesn't change: what it passes is fetched into the split.
  A new `tri.fromURL(v)` is `v` when it is exactly `/phone/app/` or a
  list `listURL` returns as it came, else null. It replaces the `listURL`
  test where a value is only a place to go back to: `handoff`,
  `claimOpened`, `openedFrom`, and touch.js's `aList`, the pop's list and
  the page it is revealed on (`revealType` asks `pathKind` today).
  On the desk nothing passes `/phone/app/`.
- A tap on a row with a thread path (`tri.threadPath`) writes `pneu:from`
  ({list: `/phone/app/`, thread, at, next: the thread paths under it as
  drawn, marks applied}) and goes there. Reading needs no vouching, and a
  heavy row opens too. The shell leaves (a tap, search, a view, a reload
  for a new worker) only with no write out. A tap waits two seconds for
  that, then stays and says it is still saving. An Undo still on the
  toast goes along (`pneu:flash`, without the subject), and only once its
  entry is read back from the tab.
- Offline (`navigator.onLine` false, or no answer to the latest check-in
  or none yet): a Home Screen app that fails to load a page has no way
  back. The tap first asks for the thread with a HEAD, two seconds at
  most. A 200: it goes. Another answer: the toast says the thread isn't
  there any more, and the page checks in. None: "This thread needs a
  connection." It goes only if the page is still visible and no later tap
  came, and writes its handoff just before; one unclaimed a second after
  (the page is still here) is removed.
- The way back is `history.back()`, as for any list. The shell keeps its
  scroll in `history.state` on `pagehide` and restores it once, on a
  traversal, when rows (not the empty first paint) are drawn and the user
  hasn't scrolled.
- An admitted shell sets `pneu:shell`. While the tab has it, the online
  pages' way back with no list to name (`storedView` answering `/`: a
  thread from a notification) and their Views sheet's Inbox go to
  `/phone/app/`. `pneu.view` and the split's `paneView` don't change.
  In the Home Screen app they go there with or without it (2026-12-22):
  a notification opens its thread in a page of its own, whose storage
  has never seen the shell, and Back from it left the app on the online
  inbox until it was killed.
- Transitions are touch.js's, with app.css's names: push as today; pop on
  the shell only if its rows are painted when it is revealed, else a cut.

### The floating controls (3b)

As docs/phone-native.md draws them: the views button (Inbox's icon), the
search capsule, Sync; tokens for glass; the page fading under them;
hidden to nothing while a sheet is open. The views sheet is static markup
in shell.html from the same templates: links to the online lists, Inbox
marked current, no counts and no Notifications item (its state lives on
the online pages). Search goes by script to `/search?q=` and the encoded
words (`form-action` is `'none'`, and stays so). Sync posts `/sync` and
says what was queued, or `tri.spacedLine`; the line says checking for
mail until those syncs' `sync` events, or 60 seconds.

### Swipe (3c)

Left only, whole swipe only: no button waits behind a half-open row.
(Since 2026-12-31 a sorted row takes one right too, one step out: here to
Later, docs/phone-native.md "The swipe, by the mail".)

- `Press` becomes one machine for a finger on a row, with one end: tap,
  hold, swipe or nothing (the scroll's). Once a hold has fired the finger
  can't swipe, and once it swipes it can't hold. A finger that leaves the
  slop swipes when it goes left and at least 1.5 times as far across as
  down. `touch-action: pan-y` on the row gives the browser the vertical. A
  press that starts within 24px of either edge is never a swipe (iOS's
  back and forward). Only that gesture's own click is swallowed, never
  the next tap's. A second finger, a `pointercancel`, a scroll or a
  hidden page puts the row back. The online list's use is unchanged.
- The row follows the finger over an accent ground with the archive icon,
  which fills at the point where letting go archives: 40% of the width,
  or a flick (0.5px a millisecond leftward at the lift, past 64px).
- Letting go past it is the sheet's Archive: the same ids, write, mark
  and Undo. On a row that can't act, the row goes back and the toast says
  why. A row archives once: a row leaving takes no gesture.

### Pull (3c)

WebKit lets the page be dragged past its top, and `scrollY` goes
negative: pull reads that, and never prevents a scroll. The mark above
the title, or with no rows the empty list's, draws itself along its
stroke with the distance and is whole at 72px. A pull is
one finger that came down with the page at its top and at rest, and then
moved it there (`touchstart` to `touchend`; the browser ends pointer
events when it takes a scroll). Crossing 72px is a Sync, once a
gesture; a finger laid on a bounce is nothing, and a second finger,
`touchcancel` or a hidden page ends it. Since 2026-12-20 the pull is
the shell's only Sync (docs/phone-native.md "Ruled"): the button it
stood beside is gone, and an engine whose `scrollY` never goes negative
has none.

### From the review

Codex, 2026-12-15, on this contract before any code; twelve findings, all
taken, two in another way. Where it asked for a number on every mark and
undo, a refresh that overlapped a write adopts nothing: one rule for the
three races. And a write asked for before the page was hidden is still
sent on the return, not checked again: it names only the ids the user
acted on.

## As built: 1a

The shell's routes exist and serve a shell that says the local inbox
isn't built yet. No mail, no store, no worker logic. Every route is a
table entry, `PhoneOnly`, so loopback, the peer listener and a client
daemon answer each 404 (`TestPhoneShellOnlyOnPhone`, `TestRefusedLocally`).

- **`GET /phone/app/{$}`**, class `phone-shell`, `no-store`. To a
  session, one document (templates/shell.html, `shellPage`), rendered
  once per process from nothing but the build: the phone head base.html
  has, the icon and launch links, the manifest, and the shell's two files
  by hash. No origin, generation, account or session, so 1b's worker can
  hash it (`TestPhoneShell` holds two servers and two phones to the same
  bytes). It is a page as far as admission goes (`phonePageRoute`): a
  Home Screen launch's `none` navigation and HEAD reach it. Without a
  session a navigation gets the gate as at `/` (since pairing by QR,
  docs/phone.md: the handoff page or the signin page, which links
  nowhere; the one-tap page that linked back here is gone).
  To a session the shell is one URL: a query, or another spelling of the
  path, is a 404 (`TestPhoneShellOneURL`), because 1b's worker answers
  that URL and no other.
- **`phone-shell`** is `default-src 'none'; script-src 'self'; style-src
  'self'; img-src 'self'; connect-src 'self'; manifest-src 'self';
  worker-src <push worker> <shell worker>; base-uri 'none'; form-action
  'none'; frame-ancestors 'none'`, the worker URLs absolute on the
  guard's host, with the base set every class carries. It can have
  `default-src` because this document never holds a mail frame, which
  would inherit it. The policy writer now carries the listener's origin,
  not the push worker's URL, and builds each class's worker URLs from it.
- **The manifest link** is on the gate's page only when it answers for
  `/phone/app/` as spelled: that is where Safari, with no session, reads
  it when the icon is added. At `/` and everywhere else the page is as
  before. `phone-pair` gains `manifest-src 'self'` and nothing else.
- **`GET /phone/app/shell.css` and `shell.js`**, class `data`. The files
  live in web/static, but `buildStatic` leaves them out, so `/static/`
  never serves them. Each answers only a query that is exactly
  `v=<the file's lowercase 64-hex SHA-256>`, compared as a string, and
  that answer is pinned (`Versioned`, `pinResponse`,
  `max-age=31536000, immutable`), but for the writer's one exception: an
  answer that carries a pending reset's `Clear-Site-Data` is `no-store`,
  as on `/static/`. Anything else on the path is 404 under
  the route's own `no-store`: there is no unpinned way to the file. The
  hash is of the bytes alone, unlike `/static/`'s, because 1b's worker
  checks bytes against it; so a repaired header on one of these files
  reaches a phone's cache only with a changed byte, where `/static/`'s
  URL changes with the header. The path is as spelled, too. The answer
  ignores `Range` and conditionals,
  so it is always the whole file: never a 206 a year-long cache would
  keep a piece of. They need a session as any static file on the phone.
- **`GET /phone/app/app.webmanifest`**, `Pairing`, class `data`,
  `application/manifest+json`, `no-cache`, fixed public bytes. No Home
  Screen exemption: iOS sends it `same-origin` (measured; "The
  design"), so a request with no `Sec-Fetch-Site`, or with `none`, is
  refused as on any other route (`TestPhoneManifest`), and the
  two-route rule stands.
- **`GET /phone/app/worker.js`**, `Worker`, class `phone-shell-worker`
  (`default-src 'none'; connect-src 'self'`), `no-store`, never
  `Service-Worker-Allowed`. A script with no listeners; nothing registers
  it. `WorkerGate` answers `Service-Worker: script` for exactly the two
  worker paths, named as constants in the gate, so the flag on a third
  route lets nothing in (`TestShellWorkerGate`), and only in origin
  form: a request target with a scheme, a host or userinfo is refused,
  for the push worker as well from this piece on. The header is all the
  gate reads, not `Sec-Fetch-Dest`: a page's own fetch can set it and
  gets the script, which is public code. What the gate holds is that
  nothing else answers a worker fetch. (iOS's own update check, a second
  after each launch, sends no `Sec-Fetch-Site`: refused when this was
  built, admitted since 2026-12-15, "What it means".) `Checker` holds
  `phone-worker` to the push worker's route and `phone-shell-worker` to
  this one. The push worker's route, script, policy and scope are
  unchanged.

## As built: 1b

The shell's worker and the page that registers it. Still no mail: one
line says whether pneu is installed on this phone, and a link to `/`.
Revised after two reviews found a version that could strand a phone on
a blank page (the case is under "Whole at every launch"). Since
2026-12-14 `phone-tokens.css` is the shell's third file, linked before
`shell.css` at its own hashed URL and listed in the manifest with the
other two, and still under `/static/` for the online pages (its
`shellFiles` entry is marked `static`); `shell.css` takes its colours
and type from it.

- **The manifest.** The server writes it into the worker at one marked
  place (`shellSet.workerScript`), per listener: for `/phone/app/` and
  each shell file at its `?v=` URL, the SHA-256 and type of its bytes;
  for the document, every header it goes out with, made by applying
  `phone-shell` for that origin, less `Pneu-Instance` (a process's), plus
  `no-store`, so the policy has one source; and a version, the SHA-256 of
  the script's template, all of that, and the worker script's own
  headers (`phone-shell-worker`, the same way), so any changed byte, a
  repaired worker policy included, is new script bytes, a new version and
  a new cache (`TestShellWorkerManifest`: each hash is what its URL
  serves, the headers what the server sends, the same bytes on every
  request, and each of the worker's own headers changes the version).
- **Install** fetches every URL with `cache: 'no-store'`, same-origin
  credentials and `redirect: 'manual'`, takes only a 200 `basic` answer
  whose bytes hash as listed, and stores them under `pneu-shell-<version>`
  only once all have: one wrong file rejects the install, and the old
  version keeps launching. A failure part way through the writes deletes
  that cache before rejecting, so no partial version stays. Then
  `skipWaiting`; activate deletes only its own prefix's other caches, and
  claims.
- **Fetch** answers only a GET navigation (mode `navigate`, destination
  `document`) to exactly the origin's `/phone/app/`, and a GET that isn't
  a navigation of a listed file at its exact URL. Anything else returns
  before `respondWith`, nothing of the request read: a query, a
  sub-path or `index.html` under the scope is the server's navigation.
  No other listener, no `importScripts`, eval, IndexedDB or message
  (`TestShellWorkerScript`, which also parses the served script).
- **Whole at every launch.** Before answering the launch, the worker
  establishes that the document and every listed file are in this
  version's cache and hash as listed. Any that isn't is fetched past the
  HTTP cache, checked and put back. Whole, before or after that repair,
  the document comes from the phone, re-hashed and built anew with the
  script's headers. Not whole:
  - the server out of reach (every repair fetch threw): the request goes
    to the network as it was, and the registration stays for the next
    launch to repair. Offline, that launch fails as it would with no
    worker.
  - the server answered, but not with the listed bytes (any status, a
    redirect, other bytes): this version has nothing verified to serve
    and never will, a later build or a session gone, so the worker calls
    `registration.unregister()` and passes the request on. The next launch
    is a real navigation the server answers itself: the shell of its
    current build, or the gate. It retires rather than stays because
    WebKit sends a worker's pass-through of a navigation as a same-origin
    fetch that isn't a navigation: a phone without a session would get a
    bare 403, not the gate, at every launch.

  That is the case the reviews found: a version whose cached `shell.js`
  was lost while the server moved to a later build served its old
  document, whose script the server no longer had, at every launch,
  online or not, and nothing repaired it. Now that launch is the later
  build's shell from the server, and the one after is from the phone
  again (`TestShellWorkerBrowser`).
- **A file** comes from the cache only as the bytes its URL names; a
  missing or wrong entry from the network past the HTTP cache under the
  same hash, written back to the cache, so a phone whose caches were
  emptied (WebKit's `Clear-Site-Data` empties them and leaves the
  registration) is whole again after one launch online; otherwise
  `Response.error()`, so a document never runs a script its URL doesn't
  name.
- **Updates come from the worker.** On every launch navigation it
  answers or passes on, after the answer, the worker calls
  `registration.update()` inside `waitUntil`, errors swallowed, so finding
  a newer build never depends on the page's script running: a broken
  version's page may not run it. The page's own `update()` stays. (iOS's
  own update check, refused when this was built, is admitted since
  2026-12-15: "What it means".)
- **The page** (`shell.js`) admits a launch only with
  `navigator.standalone === true` and a referrer empty or its own
  origin's, reading nothing of its URL. Admitted, it marks the root
  (`data-admitted`) at once: the script is parser-blocking in the head, so
  the mark is there before the body is parsed, and `shell.css` shows
  `main` and hides the fallback from it. Not admitted, it returns having
  drawn, policed and registered nothing, and never redirects: the
  document carries one static, mail-free fallback, visible by default,
  "The inbox opens from the server." and an "Open the inbox" link to `/`,
  which stays. The worker may have answered that launch without the
  server seeing it, so `location.replace('/')` would turn a cross-site
  navigation into a same-origin one ("What is trusted"). The same
  fallback is what shows if the script fails to load or throws, or the
  stylesheet doesn't load (`main` is `hidden` in the markup): there is
  always a way out.
- **The line** says whether pneu is installed on this phone (a
  controller at the script's start) or not yet, and that nothing is
  saved yet. It no longer says where the launch came from: a controller
  doesn't prove that.
- **Worker policing.** Before registering, every registration that isn't
  exactly one of the two `[script, scope]` pairs in every populated slot
  is unregistered, each awaited; then `register(..., {scope:
  '/phone/app/', updateViaCache: 'none'})` and `update()` on every
  admitted load. The pairs are one line, `WORKER_PAIRS`, in notify.js,
  app.js and shell.js (`TestWorkerPairsAgree`). notify.js allows both on
  a page carrying the push pair and updates only the push one. app.js,
  on a phone page where notify.js didn't load, removes every
  registration but the two pairs and updates neither; off the phone it
  removes every one. So `/` never removes the shell's worker.
- **A new controller reloads** once, only if the page had one at its
  start, never with a finger down. A page the server answered, taken by
  its first worker, keeps its document: usually the same shell, but a
  server restarted on a new build in between leaves that older page
  until the next navigation.
- **Known and accepted.** A second window holding an old document that
  hasn't yet fetched its script when a new version takes over shows the
  fallback link until its next navigation: the new version's activate
  deleted the old cache, and the server no longer has the old file.
  WebKitGTK, when a retired registration is still being cleared, hands it
  back to the next `register()` and serves from it, but no longer lists
  it in `getRegistrations` (the browser test notes it; Chromium brings
  it back listed, its old worker active until the update installs).
- **The seam:** `Server.shell`, an atomic pointer `New` sets from the
  embedded files, which nothing a request reaches writes. A test stores
  a `buildShell` of other bytes, or of a file changed under its old hash.
- **Without a browser:** `node --test web/shellworker.test.js` runs the
  worker itself against fakes of Cache Storage, `fetch`, its registration
  and its events: what gets `respondWith` and what is let through unread,
  whole-or-nothing at install, a wrong entry never answered, repair,
  write-back, and when it keeps or retires itself. It fails with the hash
  check stubbed to always true. It runs with the other `web/*.test.js`
  (INSTALL.md's `node --test web/*.test.js shell/*.test.js`); `go test`
  doesn't run them.
- **In a browser:** `PNEU_SHELL_BROWSER=chromium,webkit go test -count=1
  -v -run '^TestShellWorkerBrowser$' ./internal/web` (skipped without the
  variable, an engine skipped when it isn't installed). The phone handler
  on the fixture mail behind a stand-in guard, over TLS at
  `https://127.0.0.1:<port>`, stopped and started on the same port, which
  can refuse chosen paths or hold the worker script;
  `scripts/shellworker.mjs` drives Chromium, `.py` WebKitGTK in
  namespaces of its own, as the corpus runs it, and both inject
  `scripts/swcalls.js`, which records every service worker call a page's
  scripts make. Twelve checks pass in Chromium 159 and WebKitGTK 2.54:
  a launch not admitted, before any worker and again when the worker
  answers it (no standalone; a link from another origin with a referrer;
  one with `rel="noreferrer"` and no standalone), and with the script
  blocked, shows the fallback, registers nothing and makes no request to
  `/`; it installs and controls the next load; launches with the server
  stopped; a tampered entry is never served and is repaired, and with the
  server down that launch fails rather than serve it; a real push
  registration and the shell's survive the shell, `/` with and without
  notify.js, and the shell again, and a third beside them is removed by
  each; the shell's other requests (a POST body, a header of the page's),
  other navigations under its scope and a navigation to `/` reach the
  server as sent; a new build, changing `shell.js` and the stylesheet, is
  found by a plain launch (the test calls no `update()`) and takes over
  with one reload, held under a finger; a version with a wrong hash
  never installs and the old shell launches offline; the stranded case
  above; with only the caches emptied, one launch online and then one
  offline; the server refusing the files with 403 or 404 retires the
  worker and the next navigation is the server's. A driver failure in
  Chromium fails the test; WebKitGTK's two missing capabilities are
  named skips: the finger (no touch input) and which answers came from
  the worker.
- **In the corpus:** the hostile corpus's worker load
  (`harness.html?only=workers`, testdata/hostile/README.md) covers both
  workers, in Chromium and in WebKitGTK, with no skipped check. Its gate
  serves the shell's script with the headers the listener sends for it
  (`phone-shell-worker`, `no-store`, no `Service-Worker-Allowed`; pinned
  in `worker-headers.json` by `TestHarnessWorkerHeaders`), and its
  manifest lists a stand-in document, so it installs. The script
  registers at `/phone/app/` beside the push worker, and nowhere wider.
  A query, a missing cookie, or no `Service-Worker` header is refused
  at the gate, as the push worker's is. A probe served under the same
  policy can fetch its own origin, and nothing else: importScripts
  (either origin), eval, and a fetch of another origin are refused, and
  that origin, which would answer, is never asked. Only the shell's
  policy, not the phone page's, lets a page register the script. A mail
  frame registers neither worker, as assembled or with the ways in
  written back after assembly. The desk's page removes both, and the
  phone's list page keeps both and removes a stray of each at a
  narrower scope. The store and erase are step 2.

## As built: 1c

The check-in, the reset mark and a clean start at pairing. Still no
mail: the copy's database holds one thing, the reset mark the shell
recorded. The snapshot and its hash in the check-in, the copy's rows and
the 7 days are step 2.

- **The reset mark** is a string, `<name>.<count>`: the first 16 hex
  digits of SHA-256 over `"pneu-reset-mark\x00"` and the pairing's
  session hash, and how many times `pneu phone reset` has been taken for
  it. The session is the pairing's own, so the mark names the pairing,
  not the second it was made: a phone removed and added again in one
  second, or after the clock moved back, gets a mark of its own
  (`TestResetMarkNamesPairing`). The phone holds the token the session
  hash is made from, so the mark tells it nothing. The shell only
  compares it for equality. The
  count is the daemon's own file, `phone/resets.json`
  (`internal/phone/resets.go`), not phones.json, whose format and bytes
  are 781077c's, so a build that never knew of resets still reads the
  owner's phones.json (`TestStartOnOlderDirectory`); the pairing file's
  version is a constant of its own (`pairingVersion`), so phones.json's
  may move without it. resets.json has subs.json's discipline: 0600 in
  the 0700 phone directory, `O_NOFOLLOW`, size-capped, parsed by token
  (exactly `version`, 1, and `phones`, each entry exactly `name`,
  `session`, `count` from 1 to 999,999, no name twice;
  `TestResetsFile`; past its size cap it is the unreadable case below,
  `TestResetsFileCap`), written temp, fsync, rename, fsync of the
  directory. It is read once at Start. Its writes are ordered by a lock
  of its own, `rmu`, as the pairing file's are by `pmu` and subs.json's
  by `nmu`: no write holds the server's lock `mu`. A write takes the live
  set under `mu`, writes under `rmu` alone, and publishes it under `mu`
  once more; Close fences the file as it does the pairing file.
  An entry is a pairing as subs.json keys one, name and session hash: a
  reload that removes the phone or pairs it again drops the entry
  before its ack, and Start drops those of pairings phones.json no
  longer holds (`TestResetDropped`, `TestResetDroppedAtStart`). A file
  that doesn't read is subs.json's unreadable case exactly: Start goes
  on, the reason is logged, resets are refused with words to see the
  log, the mark is unknown, and the file is never written over until a
  restart reads it (`TestResetsUnreadable`). A new pairing has a new
  session and a count of 0, so its mark is none of an earlier
  pairing's. `Identify` hands the mark on as `PhoneID.Reset`, "" while
  it isn't known.
- **`pneu phone reset <name>`** is one control call, `phone-reset`. The
  daemon refuses a name with no record and a record still pairing ("no
  paired phone named"; `TestResetRefused`), and a count that would reach
  1,000,000 (remove the phone and add it again; `TestResetBound`); it
  writes the advanced count, and only once that is written, and the
  pairing checked to be the one it wrote for, arms `Clear-Site-Data` for
  the phone's next navigation with its session, in memory. A failed
  write changes nothing and arms nothing (`TestResetWriteFails`),
  unless the file reads back with the new count, as it does when the
  write failed after its rename (the directory's open or sync): then the
  count is live, the clear armed, and the answer the unknown outcome,
  since whether the count is on disk to stay isn't known; a file that
  then reads back the old count, or doesn't read, leaves the error
  standing (`TestResetWriteFailsAfterRename`). A restart keeps the count
  and forgets the arm (`TestResetRestart`). It is no removal or re-pairing: the record,
  the session, the subscriptions (active and pending), a send in flight
  and the ledgers are as they were, in memory and on disk, and the
  phone's connection stays open (`TestResetKeepsPairing`,
  `TestResetMark`). The command says, on success, that the next visit
  online clears the cached pages and stored data and the next check-in
  removes the local inbox, that the phone stays signed in, and that a
  restart first forgets the clearing and keeps the reset; with nothing
  answering on the control socket, or no socket found, that pneu
  couldn't be reached and this command reset nothing (a missing socket
  doesn't prove pneu isn't running); with the outcome unknown (no
  answer, the daemon stopped or slow, the write read back as above, a
  panic recovered once the write had begun, or a whole answer that is
  neither `ok` nor an `error` line; `ErrOutcomeUnknown`), that it isn't
  known whether the phone was reset and that running the command again
  is safe; an `error` line is a refusal, in the daemon's words
  (`TestPhoneReset`, `TestResetPhoneReplyLost`, `TestResetPanics`,
  `TestPhoneResetUnreadableAnswer`). A panic before the write is the
  internal error, with nothing written.
- **`GET /phone/checkin`** (`PhoneCheckinPath`, checkin.go): `PhoneOnly`,
  `Pairing`, class `data`, `application/json`, `no-store`, outside the
  worker's scope. To a request carrying the phone's session
  (`phoneSession`) it answers
  `{"version":1,"session":true,"reset":"<mark>","oldest":1}`, and to
  anything else (no cookie, another, a record still pairing)
  `{"version":1,"session":false}`, both 200. With the mark unknown it
  answers a session 503, which the shell treats as an outage. It reads
  nothing else of the request, runs no notmuch command and reads no
  account (`TestPhoneCheckinReadsNoMail`). Only at its path as spelled
  with no query, not even `?`: such a target reaches the handler and is
  its 404, session or not; a target the mux doesn't give the route is
  404 to a session and, without one, the 403 every route that isn't
  `Pairing` gives. It is no page, so a `none` navigation to it is
  refused and HEAD is 405 (`TestPhoneCheckin`). It exists on the phone
  listener alone (`TestListenerRoutes`, `TestPhoneShellOnlyOnPhone`).
  `oldestShell` is 1 and the shell's `SHELL_NUMBER` is 1, one line in
  shell.js; `TestShellNumber` fails unless `oldestShell` is at most it
  and both are at least 1, since a server that called its own shell too
  old would retire every phone at every launch.
- **A clean start at pairing.** (Since 2026-12-21 the arm is the
  handoff's, `POST /phone/pair/handoff`, and the navigation that takes
  it is the 303's `GET /phone/app/`: docs/phone.md "As built: pairing by
  QR". What follows is the rule as first built, with Continue's name.)
  `POST /phone/pair/continue`, the first
  time it answers `ContinueSet` to a request that doesn't carry that
  session, arms the phone's `Clear-Site-Data` through the guard
  (`ArmClearSite`, the same flag and lock as reset); its 303 leads to
  `GET /`, a navigation carrying the new session, which takes the arm
  on its 200 through `TakeClearSite`, as a reset's is taken. A repeat
  (Back to the number page, a double tap) carries the cookie the first
  303 set and arms nothing, so it never clears what the new pairing has
  made since (`TestPairingArmsClearSite`: three presses and a fourth
  after a reset, one arm; `TestArmClearSite`: the daemon arms only the
  session the record is paired with now). Two presses can both leave
  before either has the cookie, so the daemon also arms a pairing at
  most once while its record is live, in memory, dropped with the
  record: a second press after the first's `GET /` took the arm arms
  nothing, and one after a first whose 303 was lost finds that arm still
  waiting (`TestArmClearSiteOnce`, which also holds that a reset still
  arms and a new pairing of the name arms again). An arm, a reset's or
  Continue's, is held for the session it was made for: `TakeClearSite`
  gives it only to a request with that session, and a generation whose
  record of that name has another session drops it, so a record
  replaced by another pairing of the name in one reload never takes the
  old pairing's arm (`TestResetClearFollowsSession`). No pairing answer carries the
  header, and an armed clear is never taken by a `Pairing` route (the
  check-in, the manifest, pair.css): it waits for the next page
  navigation (`TestClearSiteNotOnPairingRoutes`). In the browser rig the
  stand-in guard holds the new paired record, with a session other than
  the one the browser started with, before Continue is pressed (as the
  terminal's confirmation makes it), identifies the press as that
  record, and arms only that record's session, once; the press carries the
  old cookie, the first `GET /` after the 303 the new one, and its
  answer the header, and both Chromium 159 and WebKitGTK 2.54 clear
  localStorage, Cache Storage, the copy's database and every
  registration on it.
- **The shell** (shell.js) checks in only on an admitted launch: once
  after its first paint, a frame and a task after the script runs or,
  for a page loaded hidden, after a frame once it is first shown, so
  that showing goes through the same scheduling as a visible launch
  (a return before that first check-in only asks for the frame); and,
  after the first, at once on every return (`pageshow` restoring it,
  `visibilitychange` to visible), one at a time, one asked for while
  another is in flight running after it, once; a check-in that throws
  still ends its flight. The request is
  `fetch('/phone/checkin', {cache: 'no-store', credentials:
  'same-origin', redirect: 'manual'})`, nothing of the page's URL in it.
  An answer is acted on only when it is `basic`, not redirected, with a
  `Pneu-Instance`; a 200 must be `application/json`, at most 512 bytes,
  a plain object with exactly one shape's keys as `JSON.parse` reads
  them, `version` 1, `reset` a string matching
  `^[0-9a-f]{16}\.[0-9]{1,7}$` (`validMark` holds the server to the
  same), `oldest` a safe integer from 1
  (`readAnswer`). Then (`decide`): a session with the mark recorded is
  current, with none recorded it records the mark and is current, with
  another mark, its `SHELL_NUMBER` under `oldest`, or no session it
  retires; a 404 from pneu asks `GET /phone/app/worker.js` with
  `Service-Worker: script`, and a 404 from pneu there too is a rollback,
  which retires; anything else (a throw, a redirect, another status, a
  404 without `Pneu-Instance`, a 404 whose worker script still answers,
  a body it can't read) removes nothing and records nothing.
  `data-checkin="current"` on the root says what the latest check-in
  found: it is taken off as one starts and put back only by one that
  ends current, after the mark is written when it records one; the line
  doesn't change. The recorded mark lives in IndexedDB `pneu-local`,
  version 1, store `meta`, key `reset`, read and written only in
  transactions; the database is never deleted. Unreadable, nothing is
  recorded and nothing is retired on a mark.
- **Retiring** is one routine for all four causes, each step awaited, a
  failed step stopping it there: erase the copy (none yet), wait for the
  register and update chain in flight, unregister the registration whose
  scope is `/phone/app/` and no other, whichever slot its worker is in
  (the registrations are listed again only when `unregister()` answered
  false, and it stops if the shell's is still there), delete every
  `pneu-shell-*` cache (listed again after, and stopped if one is still
  there, as an install in flight can make one late: the re-list catches
  a cache made up to that moment, not one made after), delete the
  recorded mark (a committed transaction, not read back), then
  `location.replace('/')` once, never with a finger down (the same rule
  as the reload on a new controller, and retiring drops a reload still
  waiting). A retire that stopped part way is finished by the next
  admitted launch of a shell; on a rollback server there is none, and
  what is left then is caches and a mark with no mail in them, and the
  fallback link. Once it has begun the page registers, updates and
  checks in no more. The redirect is allowed here where the unadmitted
  launch's isn't: this launch was admitted, and the server has just
  answered the page's own same-origin request.
- **Without a browser:** `node --test web/shell.test.js` runs
  `readAnswer` and `decide`, which the script exports under node, row by
  row with every malformed answer and every bad spelling of the mark;
  and runs the whole script in a `vm` against fakes (the root's
  attributes and events, `navigator.standalone` and `serviceWorker` with
  registrations whose calls the test holds or fails, `caches`, enough
  `indexedDB` for one store, a `fetch` it answers or holds, `location`,
  touch, visibility, the frame callback): admission, registration, the
  check-in's timing and flight, recording, each retire, each stop and
  the launch that finishes it. The fakes keep the rules the script leans
  on: a write in a `readonly` transaction throws; a request succeeds
  before its transaction completes, and the test can hold between; a
  transaction can abort after its requests succeeded, with no error; an
  `open` can fail; `register()` can give a registration whose only
  worker is installing or waiting; `update()` and each `caches.keys()`
  listing can be held or failed apart from `caches.delete`. Each test
  ends by finding that no handler, frame or timer callback threw and no
  fake was misused. `TestWorkerPairsAgree` also pins the
  script's one fetch, its one database, the caches it may only list and
  delete, and the order of retiring.
- **In a browser,** `TestShellWorkerBrowser` (20 checks in Chromium 159
  and WebKitGTK 2.54) adds: an unadmitted launch makes no check-in; an
  admitted one checks in once, records the mark and is current, and
  returns check in one at a time; a check-in that fails after one that
  found the page current leaves it not current and removes nothing; a
  404 of the check-in alone, a 404 without `Pneu-Instance` (of the
  check-in, and of the check-in and the worker script both), no session
  without `Pneu-Instance`, a 500, a redirect (from pneu or not), a body
  of the wrong shape or type and the server stopped each leave the page,
  the caches, the registrations and the mark as they were; the mark
  changing retires (the shell's cache and registration gone, an
  unrelated cache and the push registration kept, the mark gone, the
  page at `/` and not marked current), held under a finger in Chromium,
  and the launch after records the new mark and stays; no session
  retires to the gate's page; a shell built with `SHELL_NUMBER` 0
  retires; a rollback, served by the phone handler over a table without
  the shell's routes and the check-in, retires; and the clean start at
  pairing above. After each check where the server refuses the shell's
  files and the worker retires (403 and 404), the refusal lifted, one
  launch online and then, with the server stopped, a launch from the
  phone. The finger and which answers came from the worker are
  WebKitGTK's named skips, as before.
- **The rig's WebKitGTK store is persistent**, as a Home Screen app's
  is: `scripts/shellworker.py` keeps its website data under a directory
  the test makes in its temporary HOME. With the ephemeral store it had,
  once no page or worker of the origin held Cache Storage open (a
  retired worker gone and the server's 403 page navigated away; equally
  an origin left on `about:blank` for 40s while its worker stops),
  WebKitGTK 2.54 dropped a cache's entries and kept its name, and from
  then on a `put` to any URL the cache had held resolved and was never
  seen by `match` or `keys`. A shell registered again at the same
  version then looked whole online, repairing from the network on every
  launch, and failed offline. What would show the same on an iPhone is
  an offline launch failing right after an online one, after the app sat
  closed or after a retire and re-register (step 4's to check).

### Known and accepted (1c)

- **A new controller just before a retiring answer.** A
  `controllerchange` in the moment before a retiring answer arrives
  reloads the page in place of the move to `/`. The reloaded document
  checks in and finishes the retire.
- **A restart between Continue and the page after it** loses the armed
  clear, which is held in memory only. The mark, which names the
  pairing, still retires a shell left from before at its first
  check-in.
- **A newer `pneu phone reset` against an older running pneu** gets the
  same `ok` for an arm alone as for a written count. `pneu update`
  restarts the daemon with the command, so the two are the same build
  but for that moment.

## As built: 2a

The server's half of step 2: the snapshot, its route, and its hash in
the check-in. The shell doesn't store or draw it yet (2b); it reads past
the new key.

- **One list, two outputs.** `listData` (read.go) takes a context, not a
  request, and returns what a list shows: each row (the page's `row`,
  with the deciding message raw, its why-line and its own section), the
  folds, whether the list is in sections, more, the unsorted date, and
  the accounts that failed by name with each one's error. `list()`
  renders every view from it and `snapshotBytes` (snapshot.go) builds
  the snapshot from it, so the merge, the attention order, the folds and
  the errors are one code path. The page draws a why-line only on Later
  and Noise and a section header only above the first row of each, as
  before; its output for every view is what it was, byte for byte (the
  list tests, `TestHarnessThreadPage`, and `TestListPagesGolden`, which
  holds every view's page on the desk and on the phone listener, sorted
  and unsorted, paged, over the sorting bound and with an account
  failing, on a fixed clock, zone and generation, to
  `internal/web/testdata/lists`, written by the build before `listData`).
  `merged` and `selves` return their errors and log nothing; the page
  logs them as it did. `TestSnapshotIsThePage` runs the fixture's real
  `GET /` and `GET /phone/snapshot` on one server, sorted, unsorted,
  with attention off and with levels alone, and holds them row by row:
  order, ids and the thread's other ids, authors, subject, total,
  flags, attention, who decided and the message, section, and folds.
- **The bytes are the mail's, the verdicts' and the config's alone.**
  No clock, zone, view label, generation, session, origin or request
  value is in them. Asked twice, from a second server on the same mail,
  by another phone with its own session on another origin, after a view
  bump, and from servers whose clocks stand on either side of a new year
  with `time.Local` and notmuch's `TZ` in other zones, they are the same
  bytes, while the page beside them changes (`TestSnapshotDeterministic`).
  So the design's view label "taken before the query" and the
  snapshot's own time are not carried: neither can be in bytes a hash
  proves. The copy's age is the shell's own record of when a check-in
  last proved it, and reconciling is by hash. A read that failed (an
  account's query, a user.name, a snippet) can give other bytes, and the
  hash moves with them; a build that raced a verdict change can mix two
  generations, as the page can, and the next check-in's hash corrects
  it.
- **The format** is one object written by `encoding/json` from structs
  (`snapshotDoc`, `snapRow`, `snapFold`, `snapWhy`), keys in their
  order: `version` 1, `accounts` (every account, the server's order),
  `failed`, `sections`, `rows`, `fold`, `more`, `unsorted` (unix seconds,
  0 for none). A row: `account`, `thread`, `url` (`/t/` and the two
  path-escaped, which for a config's account names and notmuch's hex
  thread ids is what `encodeURIComponent` gives), `ids` (the matched
  ids, raw, oldest first), `rest` (the thread's others), `heavy` (the
  bounds, below), `authors` (the page's short form), `subject` (`(no subject)` as the
  page has it), `total`, `unread`, `flagged`, `attach`, `ts`, `attn`,
  `by` (correct.go's words, `none` for a sorted row nothing judged),
  `msg` (attnBy's message: the decider's, or with none the last matched
  id; `""` on a row the bounds made heavy for it), `why` (on every row a
  verdict placed, Now's included; null
  otherwise), `sec` (on every row of a sectioned Inbox: `now` or
  `today`, an unsorted account's rows `today` with `attn` ""), `snip`.
  A fold: `view`, `name`, `authors`, `count` ("1,234"), `more`, `href`.
  Every array is `[]` when empty, never null. `AllAuthors` and the Gmail
  path are not carried. Go's encoder escapes `<`, `>`, `&`, U+2028 and
  U+2029, and the hash is over the bytes as sent.
- **Bounds** (`TestSnapshotBounds`, and `TestSnapshotProductionBounds`
  for the values as built): at most `PerPage` rows (a server configured
  for more cuts and says `more`: `TestSnapshotPerPage`, 51 threads at 60
  a page); authors, subject and a fold's authors 300 code points
  (`TestSnapshotFoldAuthorsCut`), the snippet 240, cut on a rune
  boundary after each invalid byte is made U+FFFD as the encoder would,
  so the count is the shell's; ids counted in UTF-8 bytes, multibyte ids
  at the boundary included. A row is `heavy`, with `ids` and `rest` both
  `[]` and its snippet kept, for any of four reasons. Its ids number
  more than 500, or hold more than 16 KiB: it keeps its `msg`
  (`TestSnapshotHeavySnippet`, a 501-message thread). Its `msg` is over
  1 KiB: an id cut short names no message, so it is refused, not cut,
  and `msg` is `""`. It is sorted and its `msg` is `""` or not one of its
  matched ids (no matched ids at all, or a decider among the thread's
  others): `msg` is `""`. Its ids aren't ones the shell takes as they
  are (`usableIDs`: no matched id, an empty one, one holding a control
  character, one twice; a Message-ID is whatever its sender wrote):
  `msg` is `""`. The shell takes a light row only with usable ids and,
  when sorted, `msg` among its `ids`, and one row it refuses refuses the
  whole snapshot, so the server never sends one (`TestSnapshotRowsTheShellTakes`
  runs such rows through shell-list.js). A body over 1 MiB is an error
  (`snapshotMax`), never a shorter object: the route answers 500 in
  words and the check-in `"snapshot":""` (`TestSnapshotTooLarge`). `ts`
  is the thread's date as notmuch gives it, whatever zone its Date
  header was written in, and `unsorted` the date sorting stopped at
  (`TestSnapshotDates`).
- **The snippet** is `snippet()`, the thread page's function, of the
  row's newest matched message (the last matched id, taken before the
  heavy rule), never a newer reply outside the inbox, and not the
  deciding message when that is older (`TestSnapshotSnippets`, which
  also holds every fixture row to the thread page's snippet, an
  HTML-only message and an empty one to `""`). The ids the cache lacks
  are read in one `notmuch show --entire-thread=false --exclude=false`
  an account (`notmuch.Texts`; `TestTexts`). It leaves out
  `--include-html`, so an HTML part comes without its content, but every
  other text part comes with it, a text attachment's included; the
  snippet is read from the first `text/plain` part that isn't an
  attachment or under one (`notmuch.PlainPart`). So `Texts` reads at
  most `notmuch.TextsMax` (8 MiB) of output: past it the run is stopped
  and the batch fails whole, which is snippets that failed
  (`TestTextsBounded`, `TestSnapshotSnippetsOverTheirBound`). The cache
  is in memory, by account and id, 2048 entries, the oldest dropped
  (`TestSnippetCache`). Every sync's end (gmi's `OnSynced`, whatever it
  did; cmd/pneu `onSynced`, `TestOnSyncedDropsSnippets`) calls
  `Server.Synced`, which drops the account's entries and advances its
  epoch; a read begun before the drop is never stored after it
  (`TestSnippetCacheAcrossASync`: a `show` held after it read the old
  text, a sync, a build that keeps the new text, then the held one
  released, and the next build has the new text). A read that fails is
  `""` for its rows, kept nowhere, and logged as a count with the
  account's name (`TestSnapshotSnippetFails`). Reading writes
  nothing: the tests compare each account's `count --lastmod` and its
  unread mail before and after, and allow only `search`, `show`, `count`
  and `config` among the commands run.
- **`GET /phone/snapshot`** (`PhoneSnapshotPath`): `PhoneOnly`, not
  `Pairing` (the session is needed), class `data`, `application/json`,
  `no-store`, outside the worker's scope and not in its manifest. Only
  at its path as spelled with no query; HEAD 405; a `none` navigation
  refused; without the session 403, or the gate's page to a navigation
  (`TestSnapshotRoute`). On the phone listener alone
  (`TestListenerRoutes`, `TestPhoneShellOnlyOnPhone`). A snapshot not
  built within `snapshotWait` is a 503 in words (below).
- **In time, and cut short.** The route and the check-in build the
  snapshot under `snapshotWait` (checkin.go), a third of the phone
  listener's write deadline (`PhoneWriteWait`, 30 seconds, so 10).
  Past it the check-in answers its mark and the oldest shell with
  `"snapshot":""`, so a shell learns a reset or a retire however slow
  the mail is, and the route answers 503 (`TestSnapshotDeadline`, a
  `search` held past it, with an account sorted and without). A build
  whose context ended, by that deadline or the phone going away, is an
  error and nothing else: not a failed account, not a missing snippet;
  nothing of it is hashed, kept in the cache or logged as either
  (`TestSnapshotCancelled`, cancelled during the list and during the
  snippets). A sorted account's scan is shared and runs under its own
  minute, so it goes on after the request leaves and the next check-in
  may find it done.
- **The check-in** answers a session
  `{"version":1,"session":true,"reset":"<mark>","oldest":1,"snapshot":"<hex>"}`,
  the lowercase SHA-256 of `snapshotBytes`, the function the route
  answers from (`TestSnapshotCheckinAgree`: equal, and after a tag
  change both move and still agree; `TestPhoneCheckin` pins the bytes
  on a server with no accounts). A mark that isn't known is still the
  503, before any mail is read. Without the session nothing of mail is
  read: no notmuch command runs (`TestPhoneCheckinWithoutSessionReadsNoMail`,
  a recording stand-in for notmuch). With it, the check-in runs the
  snapshot's commands, the same ones as the route on an equally cold
  server, and writes nothing (`TestPhoneCheckinReadsWhatSnapshotReads`).
  Its version stays 1. shell.js's `readAnswer` took exactly the four
  keys, so it now also takes the five with `snapshot` `""` or 64
  lowercase hex, and returns what it did (web/shell.test.js); 2b reads
  it.
- **A partial result is marked.** With an account failing, `failed`
  names it, its rows are gone, the others' stay, and the check-in's hash
  is of those bytes (`TestSnapshotPartial`).
- **Logs** on the snapshot's and the check-in's path name an account and
  a count or a fixed phrase: the inbox didn't read, user.name didn't
  read, so many snippets didn't read, over its size bound, not built in
  time, and the scan's mail kept changing. Never a query, a path,
  notmuch's words, an error's own words, an id or anything the mail
  wrote (`TestSnapshotPartial`, `TestSnapshotSnippetFails`).
  `TestSnapshotLogs` and `TestPhoneCheckinLogs` hold it for every call:
  healthy, a build logs nothing at all; then each notmuch run the
  healthy build made (the scan's counts and search, the other account's
  search, each account's user.name and snippets) fails in turn, each
  occurrence on a fresh server, with words on its stderr, and every
  line logged is one of those phrases and none of the words.
- **Cost.** A session's check-in builds the snapshot to hash it, which
  is what rendering Inbox's first page costs, plus the snippets. On an
  account Inbox doesn't sort: one `search` (51 threads), the uncached
  snippets' one `show`, and `config get user.name` once per process. On
  a sorted account: `count --lastmod` to find its scan cached, and on a
  miss the scan (a `count`, `search` in chunks of 2000, a `count`). The
  scan ends once its offset passes the bound or a chunk comes back
  short, and never asks for a limit of none: mail arriving between
  chunks makes a chunk repeat threads, and the revision check reads the
  scan again (`TestAttentionScanEnds`: nine notmuch runs in that
  interleaving, where a limit of none would run it until its minute is
  up).
  Warm, a check-in is one notmuch command an account. On the fixture the
  snapshot is 17 rows and 10,014 bytes sorted, and 21 rows and 11,046
  bytes unsorted. Nothing
  caches the bytes or the hash; step 3, where each hello and view event
  is a check-in, decides whether it needs to.

### Known and accepted (2a)

- **Mail changed under a Message-ID outside the server's engine** (a
  manual `pneu gmi`, which runs lieer in its own process, or a hand
  edit) keeps the snippet read before it until the account's next sync
  through the engine ends, which can be late.

## As built: 2b

The shell's half of step 2: the copy, its erase, and the list drawn from
it in the phone's look. Nothing in the list acts on mail; a row is a
link to the online thread.

- **Two scripts.** The store, the validator, the renderer, the dates and
  the sync line are `web/static/shell-list.js`, a fourth shell file
  (`shellFiles`, a route entry, a parser-blocking `<script>` in the head
  before shell.js, so the worker's manifest lists it). It defines
  `pneuList` and runs nothing. shell.js keeps 1c's admission, policing,
  registering, check-in and retiring, and gains the refresh. 1c's half
  stays where it was because moving it would change what 1c's tests pin.
- **Three things, kept apart.** What the latest check-in proved, what
  is saved, and what is held only in memory are separate, and the line
  under the title says each. *Proved* is the server's latest word: the
  check-in's `snapshot` key (the hash of the bytes `/phone/snapshot`
  would answer now) is the drawn rows' sum, or the rows were fetched
  since. Once a check-in answers another hash the rows are `stored`
  until a refresh proves them again; an answer that never came (no
  connection, a timeout) leaves the proof and says so. *Saved* is the
  copy in IndexedDB. *Memory* is a snapshot drawn for this load alone
  because the store couldn't take it or the mark wasn't recorded: proved,
  and "not saved on this phone".
- **The copy** is `pneu-local`'s `meta` under `copy`: `{text, proved,
  sum}`. `text` is the response body decoded with a fatal UTF-8 decoder
  that keeps a BOM, so it encodes back to exactly the bytes received and
  `sum` (SHA-256 of `TextEncoder` over it) is the hash the server took
  of its bytes; a body that isn't UTF-8 is no snapshot. `erase` beside it
  is the generation, 0 when absent, and `reset` the mark; the store holds
  no other key (`TestShellListStore`). A refresh reads `copy` and `erase`
  in one transaction before its check-in goes out (`load`). Each write
  of that refresh runs in a readwrite transaction that first reads
  `erase` and `copy`, and writes only while the generation is the one
  the refresh read and the record is the one it read, bytes, `proved`
  and `sum` (`when`, `sameRecord`): the mark (`recordMark`), the
  snapshot (`store`) and the renewal of `proved` (`renew`). Which write
  landed last decides, never the phone's clock: a copy proved a minute
  ahead by a clock since corrected is replaced like any other. A write
  that finds the generation moved or the record changed writes nothing,
  and the refresh reads the store again and draws what it holds, proved
  only when its bytes are ones the server just vouched for (`settle`).
  So a second document's late answer can't record a mark a retire just
  forgot, nor put back a copy an Erase just took: the first item of
  "Known and accepted (1c)" is closed.
- **Bounds.** Each store operation (the open and the transaction
  together) and each digest ends within 5 seconds (`STORE_MS`), aborted
  past it; each fetch, its body included, within 20 (`FETCH_MS`, an
  `AbortController`). A late completion changes nothing. A body is read
  through its stream to its bound and no further, and one whose
  `Content-Length` is past it is not read at all.
- **What a refresh reads.** `judge` takes a record only with exactly its
  three keys, `proved` within 7 days and not more than 5 minutes ahead,
  `text` a valid, complete snapshot and `sum` its own digest. Anything
  else stored is erased unread and never drawn (`eraseIf`, which
  erases only while the generation and the record are the ones it
  examined, so a copy another window stored or renewed in between, the
  same bytes included, stays), then the store is read once more. The
  list is unpainted (`data-loading`, the root's from the script in the
  head, since 2026-12-29: before the first frame) until that read ends,
  or a second has passed, so a launch with a copy never shows the empty
  state first, and a list switched to waits behind the one left
  (docs/phone-native.md "Page transitions").
  A read that fails is `{at: null}`: no erase, nothing drawn as current.
- **The 7 days hold in memory too.** Rows drawn, or waiting under a
  finger, leave at their 7 days (or once dated more than 5 minutes
  ahead) by the phone's clock alone, on a return, at a finger's lift and
  each minute while the page is visible, whatever the store does; the
  store's copy is erased at the next read that works.
- **The check-in's hash** decides (`proof`): `""` is "couldn't check"
  (the server couldn't build it; the 4-key answer of a 2a-less server
  reads the same); the stored copy's `sum` proves it and only `proved`
  is renewed; a complete snapshot this load already holds in memory with
  that sum is stored without a second fetch; anything else fetches
  `/phone/snapshot` (`cache: 'no-store'`, same-origin credentials,
  `redirect: 'manual'`), and only pneu's 200 of JSON within 1 MiB that
  validates whole is used, whether or not mail changed between the
  check-in and the fetch. A complete one is stored with `proved` now
  and drawn proved; a partial one is never stored, names the accounts it
  lacks under the line, and is drawn for this load only when no complete
  copy is shown or waiting. Rows that won't build are a failure of their
  own: nothing stored, nothing drawn changed.
- **One path for storage failures.** Whichever of the copy's read, the
  mark's read and the mark's write fails, the page isn't marked current,
  the snapshot is fetched and drawn from memory, and `data-sync` ends in
  a final state. A renewal the store refuses keeps the rows proved and
  says "couldn't save".
- **Generations on what is drawn.** Everything drawn or waiting carries
  the erase generation it was read or fetched under. Rows from memory,
  a replacement released at a finger's lift, and rows a return finds
  under a moved generation are dropped when the store says another
  document erased; with no store to ask, the generation the page saw
  last stands.
- **Validation** (`pneuList.snapshot`) is on read as on write: exact
  keys at every level, version 1, the server's bounds (50 rows, 300 code
  points of authors and subject, 240 of snippet, `msg` 1 KiB, ids 500
  and 16 KiB, the body 1 MiB), account names as the config takes them,
  thread ids as notmuch gives them, `url` exactly the one built from the
  row's account and thread, each fold's `view`, `name` and `href` one of
  two constants, `count` as `commas()` writes it, no lone surrogate in
  any string, and a `ts` a Date can hold. It is a check of the
  producer's rules, not a second producer: it holds the relationships
  snapshot.go, read.go and correct.go keep. Only a sectioned Inbox is
  sorted, its rows Now or Today with `sec` to match; an unsorted row has
  `attn`, `by`, `msg` `""` and `why` null; a decider has its why-line,
  its word as `whyOf` writes it, the user's own only for a rule's, and
  `none` has none; a row that isn't heavy has ids, none empty, repeated
  across `ids` and `rest` or holding a control character, and its `msg`
  one of them; a thread appears once; folds come only under sections,
  Later before Noise. The word lists are one line each so
  `TestShellListWords` reads them and holds them, the section names,
  the keys and the bounds to the server's. `TestShellListTakesSnapshots`
  runs it under node on the route's bytes from the fixture: sorted,
  unsorted, levels only, partial and heavy.
- **Drawing** builds the rows off the document (`render`) with
  `createElement`, `setAttribute` and `textContent` only, and puts them
  on the page in one step; icons are clones of `#icons` in shell.html
  (base.html's `phone-ico` set for Now, Inbox, Later, Noise and the
  star, and a paperclip, static SVG markup because the shell's policy
  has no `data:` image). Rows keep list.html's names. No row draws a
  why-line (Now's did until 2026-12-31); the snapshot still carries `why`,
  since a shell already on a phone refuses rows without it. Dates are `shortDate`'s three
  forms in the phone's zone and clock, redrawn on every return and each
  minute. A new set of rows waits for every finger to lift, the old ones
  staying as they were; at the lift the generation is read again first.
  What waits is reconciled as what is drawn is: a partial never replaces
  a complete copy waiting, a second refresh never unproves a waiting
  replacement whose bytes still match, and one the store has since gone
  back from is dropped. A redraw keeps the scroll position.
- **The root's marks.** `data-copy` is `proved` or `stored` (on the
  phone, not proved by the latest word), absent with none or for a
  partial held in memory; `data-sync` is the refresh's state,
  `checking`, `ok`, `offline` or `failed`, and always ends in one of the
  last three. Step 3 lets a row act only under `proved`.
- **Erase this phone's copy** sits at the foot when a copy is stored
  (since 2026-12-21 the views sheet's last row: "As built: the foot
  smoothed").
  Its ask is inline, an `alertdialog` with Cancel and Erase. Erase first
  aborts any write of a refresh still open (one already committing lands
  first, and the erase takes it away), then runs one transaction; a
  second tap while it runs is nothing. The rows stay, under "Erasing
  this phone's copy…", until it is done, then go; a failed one says so,
  keeps the rows and the button, and can be tried again. From the first
  tap the load fetches, stores and renews no copy, and it still checks
  in on a return and retires on a reset or a rollback. The shell and its
  worker stay, and the next launch starts from none.
- **Retiring** erases the copy first (1c's routine, unchanged in order),
  and the rows go before anything else is removed.
- **A return before the page is shown** (a `visibilitychange` or a
  `pageshow` while the document is still loading) is no check-in: the
  first goes out after `show` and a frame.
- **Tests.** `web/shell.test.js` runs both scripts whole in a `vm` over
  a fake phone that two documents can share: elements that refuse every
  markup sink, a URL or style set as a property and any attribute not on
  the pinned list; IndexedDB's rules (structured clones, readonly
  transactions that overlap, readwrite ones in order, a request outside
  its transaction's active time throwing, one request failing alone,
  `abort()` and its end); and holds on each boundary (a request, a
  commit, the open, the digest, a fetch's body after its headers),
  with timers that fire in order on a fake clock that a bare `new
  Date()` follows. It covers the validator against one mutation per
  rule, the 7 days and the 5 minutes, the dates across a DST change, the
  line, the bounds, the storage-failure path, Erase against a write in
  flight and a late check-in, and the two-document cases (an erase or a
  store by another document between a read and a write). Each rule was
  checked by breaking it and seeing a test fail. `TestShellTextOnly`
  pins every `setAttribute` in shell-list.js as an exact (name, value)
  pair and every class as a literal, and refuses a property write of a
  URL or style; `TestWorkerPairsAgree` runs its word list over both
  scripts. The hostile corpus draws the list under the shell page's
  policy in both engines (testdata/hostile/README.md).
  `TestShellWorkerBrowser`, in both engines, adds: the goal (online,
  then the server stopped and the same rows, in order, from the phone),
  the origin's whole storage after a launch with mail drawn (one shell
  cache with the document and its files, `pneu-local`/`meta` with
  exactly its three keys, no other storage), a copy changed in IndexedDB
  with its sum made to match drawn as saved and never proved until the
  server's replaces it, watched over the whole launch, a tag change
  redrawn on a return, a copy 8 days old and one an hour ahead erased
  and never drawn, Erase with the snapshot still out, a partial
  snapshot not saved, hostile strings in every drawn field read back as
  text and a `javascript:` url refusing the snapshot whole, no request
  for `/t/`, `/body`, `/part` or `/img`, the copy gone after every
  retire, and rows held under a finger until the lift (Chromium;
  WebKitGTK has no touch input). The rig's touch is on the title: a row
  is a link where it used to press. `TestPhonePreview`'s guard carries
  a reset mark, so `scripts/phoneshot` captures the shell with a real
  check-in.

## As built: 3a

The stream, reconciling and the row's actions, to the contract above. A
tap on a row is still a link; the handoff, the floating controls and the
gestures are 3b's and 3c's.

- **Shared files.** `triage.js`, `touch.js`, `attn.js`, `resume.js` and
  the new `dialog.js` (`Arming`, `dialogKey`, `field`, out of actions.js)
  are shell files, and the sheet's, the toast's and the chooser's rules
  are `phone-sheets.css`. The shell's root has `data-shell`, under which
  touch.js reads no storage and hears no `pagereveal` until its `start`
  is called (3a had no transition and no handoff, and didn't).
  The lists' and threads' goldens hold the online pages to the new links
  alone.
- **`shell-act.js`** is the shell's third script of its own: pure
  functions (`outcome`, `cannot`, `markOf`, `handed`) and `start(page)`,
  which shell.js calls at an admitted launch's `show`. shell.js hands it
  the rows drawn, whether a row still stands, why it may not act, and
  `mark`, `unmark`, `asked`, `ended`, `ease`, `checkIn`; it answers
  whether it holds the page.
- **Vouched for** is one flag beside the bytes drawn. `fronts` counts the
  times the page left the front; a refresh carries the one its check-in
  went out under, and its bytes vouch only if that is still the count.
  One sent hidden carries none.
- **A refresh that overlapped a write** is told by two counts, writes
  asked for and ended. `live`, which every store, match and draw of a
  refresh already asked, now also wants both unmoved since its check-in
  went out, and equal. The check-in owed is the one a second after the
  last write ends.
- **Marks** are `pneuList.marked(doc, marks)`, a new document each time;
  the copy's is never changed. Adopting bytes empties the list of marks.
  Bytes that are the ones already drawn end them at once, and the rows
  are drawn again when the hold ends.
- **Holds** are asked for in one place (`held`), and looked at again
  (`ease`) after the event that ended one has run whole.
- **The sheet of a row that can't act** has the reason as a line of its
  own (`touch.sheet`'s new `note`) and only Cancel.
- **Each row has an Actions button**, unseen, as the online list's rows
  do, so VoiceOver and a keyboard reach the sheet a hold opens.

What departs from the contract, and why:

- A reload for a new worker waits for the writes out and for an open
  sheet, not only for a finger: it would lose the answer and its mark.
  Retiring still waits for neither.
- An attention Undo that restored nothing (`kept`) leaves its mark on
  until the check-in: the contract ends an undone write's mark, but here
  nothing was undone, and the row would come back for a second.
- The desk's and the online phone's `attn.js` listens for the window's
  `blur` as it loads, so a document that isn't admitted has that one
  listener, which does nothing with no chooser open.
- A toast in hand whose Undo is a sweep's (Trash all, Archive all,
  Clear) shows its words without the Undo: that one is several requests,
  which the shell never sends.

Tests. `web/shell.test.js` runs the shell's eight scripts whole in its fake
phone, which gains a tab's storage, an event stream, dialogs and a server that
writes, locks, refuses and goes quiet. Each rule of the contract has its
own test, named for it: a write before, during and after each step of a
refresh; an undo inside one; bytes waiting under a sheet when a write is
asked for; a partial; another window's store and another window's erase;
each outcome with the server's real bodies; a return; a retire with a
write out; a hidden load. Each was checked by breaking the rule and
seeing it fail. Two that nothing the page does reaches, because the sheet
is closed or replaced first (that a row still stands compares its ids as
well as its thread, and that the pick looks again at whether the row may
act), are asked of what the two scripts hand each other.
`TestShellTextOnly` covers shell-act.js with the same
lists, and `TestWorkerPairsAgree` pins its requests and its storage keys.
`TestShellWorkerBrowser`, in both engines, holds a row (the engine's
events, synthesized), archives it and reads the server's list, undoes it,
is refused by a first pull with the row back, and reloads to the server's
list. In WebKit the stream's hello can come before the first check-in, so
a launch is one check-in or two.

### What the reviews changed (3a)

Codex and a second reviewer, 2026-12-15, on the code; each sequence is a
test in `web/shell.test.js`, "what the reviews of 3a found".

- The copy could bring a row back, or take an undone one away, after its
  mark had ended. `unsettled` holds from a write until bytes are adopted,
  and `wrote` aborts the copy on its way in, its transaction made or not.
- A stored record the page knows to be older than what it has shown is
  never drawn over it: what the store held before the server's word for
  other bytes (`older`, a sum, set in the one place bytes are adopted,
  from what the store last held, `kept`, so one that can't be read then
  changes nothing). It is known so until the store is read holding other
  bytes, another window has erased, or nothing newer is drawn or waits.
- A reconciliation owed is its own fact (`due`): anything that asks for a
  check-in sets it, and only one that adopted or matched ends it. While it
  is set, rows or none, another is asked for (`owe`, as every refresh ends
  and as what waited is let go): after a second, then twice as long each
  time, a minute at most, only while the page shows. So a 502, or a 503
  for a first snapshot, is asked again. With no connection, the next
  return or hello is it. So a list the server can't confirm, an account it can't read
  included, is asked about once a minute while it is looked at.
- A hash that is the drawn bytes' vouches for them at once, though the
  fetch that follows fails or they are a partial, never stored. Vouching
  for a partial leaves a complete copy that waits.
- A return reads the store again before its check-in goes out, one that
  finds a refresh still reading it included (`returns`): another window
  may have erased. It is still one check-in.
- An Erase left its toast with the subject on screen; the ruling is in
  the contract. It also left a redraw owed under its question undone.
- An Undo was lost to a new worker's reload.
- A `locked` write could take 40 seconds twice over, and one a suspended
  page woke to was sent again past them.
- Another window's write on the toast's thread was said only once every
  write here had ended, and never with the tab's storage refused. An event
  not known to be this page's own is put to the entries there are at once,
  and again as the write out ends, to its entry; one that may be that
  write's is put to them all then.
- An entry made here didn't say how the row was (`prev`), so an online
  list in the same tab couldn't put its flags back. It is the row the
  write was sent on: the bytes drawn with the surviving marks of the
  writes before it.
- A page brought back with its reload begun took the toast it had left for
  the next document. Once it moves it takes nothing and shows no Undo.
- A retire that waited for a finger never moved if the page hid first,
  and its minute went on.
- A shared file that failed to load broke the launch after the fallback
  was hidden. shell.js asks for all of them before it admits.
- A check-in asked for before the one in flight had gone out was a
  second.
- With the server unable to read an account, every row said it needed a
  connection.

### Known and accepted (3a)

- Chromium sometimes takes 30 to 54 seconds to hand the page to a new
  version, all of it between the new worker's installed and activating.
  It comes of the page and the old worker both calling `update()` on one
  launch. Measured 2026-12-15 on the browser test's oldest-shell check,
  repeated: slow in 4 of 25 as built, in 4 of 25 with the worker's call
  outside `waitUntil`, and in none of 25 with either call alone. WebKit,
  the phone's engine, was never slow in 60 (0.14 seconds at most), so
  both calls stay: the page's is the one the design relies on, and the
  worker's is for a version whose page is broken. The test waits 75
  seconds.
- Bytes that arrive under an open sheet wait, so the sheet of a row that
  wasn't vouched for can go on saying it isn't checked until it is
  closed, though the server has answered.

## As built: 3b

To a thread and Back, and the floating controls, to the contract above.

- **One way out.** A tap on any link, a view and a search are one `want`
  in shell.js: where to, whether it is a thread, what to say with no
  connection. `move()` is still the only way off the page, with a write
  out, an Erase under way or a sheet open holding it, and `want` goes
  before a new worker's reload. A later tap replaces it; a hidden page
  and a retire drop it.
- **Leaving is one state** (`going`), from the moment the browser is
  asked until the page has gone or is known to have stayed: ten seconds
  with no navigation, or a return to the front. That is the limit, ruled
  so: a navigation may still be pending then, but the page works again,
  its writes and a reload that waited included. Meanwhile a newer tap
  takes its place, no write, Erase or reload starts (a row's sheet says
  "Opening the thread…"), and check-ins and the stream go on. A chosen
  thread outranks a reload, which waits for the page to have stayed; what
  else was held off resumes then too. A reload begins only with the page
  in sight. A retire drops every move before its own, one the browser was
  already asked for included, and its own may begin hidden: it is then
  asked for once more when the page is back in sight.
- **The way to a thread** leaves `pneu:from` and the toast's entry
  (`depart`) and takes both back once the page has stayed. It was only
  slow if it hides after that, so both are left again as it does, stamped
  then. The threads under the row are the list's as it was tapped.
- **Whether there is a connection** is looked at at the tap and again as
  the page leaves, and an answer from before the page last came to the
  front says nothing. The tap's own 200 stands.
- **A deadline is a time on the clock**, looked at when the answer comes
  and not only by its timer: a tap's two seconds, a HEAD's, a fetch's
  twenty, each account's sixty after a Sync. A write's answer is the
  exception: late, it still says what was done. It is the last word too: a
  tap whose time is up by then, its HEAD out or not, is dropped before it
  is said.
- **The server's latest word is one thing** (`spoken`): the check-in's
  hash, then the sum of the snapshot fetched after it. Rows that aren't it
  are proved no more, and while it isn't adopted a check-in is due, though
  the hash had matched; rows it has proved are owed none, though another
  window changed the store meanwhile. The record known to be older than what was shown
  (`older`) is so only while bytes newer than it are drawn or wait, and
  fresh ones that wait outlive the 7 days of those drawn.
- **Back's scroll** is put back after the line and the Erase button are
  drawn, since they give the page its height; a touch, a wheel or a key
  first wins over it. (Since "As built: the foot smoothed" it is the rows
  and More in the inbox, drawn together.)
- **The views sheet's links and the search sheet** are base.html's
  `phone-stations` and `phone-find`, which the online pages' sheets are
  made of too. The sheet lists every view; `shell.css` shows Later and
  Noise while the list is sorted. The dialogs stay in the document and
  are closed or open; one open counts as a hold (`holding`). Since
  docs/inbox.md "As built: 6B" the views button is the capsule's left
  half (`phone-piles`), Later's count is written into the sheet's Later
  row at run time, and nothing of the snapshot's folds is drawn under
  the rows.
- **Sync** is `left`, the accounts the answer queued that haven't ended,
  each for its own 60 seconds. Its answer, after a check-in that found no
  connection, is a connection: the page checks in.
  One whose `sync` event came before the answer isn't waited for. When
  the last ends the page checks in, whether or not anything came: the
  line then says when the rows were proved, not when mail last moved.
- **The controls are named one by one** for the page transition (`views`,
  `strip`, `compose`, in app.css's rules too; `views` is the capsule's
  since 6B; `resync`, the Sync button's, went with it on 2026-12-20). A name on what holds them
  makes it the root of their backdrop, and the glass blurs nothing:
  the captures showed it.

What departs from the contract, and why:

- A list is asked for with the HEAD too when the connection is in doubt,
  not only a thread: a Home Screen app has no way back from either. Any
  answer of pneu's lets a list go.
- An answer without `Pneu-Instance` (a proxy's 502) is no connection, not
  a thread that is gone.
- A leave waits for an Erase under way as it does for a write.
- A finger that lifts is given 100ms for its click, and until that has
  run nothing is redrawn and nothing leaves but a retire: the click would
  land on a row no longer there.
- The contract's second before an unclaimed handoff is removed is ten: a
  slow tunnel takes more than one. An Undo on the toast is as a rule over
  by then; a return to the front brings it back sooner.
- On the narrow phone a keyboard's Back is the bar's (`leave`). In the
  wide split an entry that takes another's place keeps the list it was
  opened from (`keepFrom`), though not the threads under it when the
  thread is another. An advance whose page was only slow leaves its
  handoff again as it hides (`leftSlow`), unless the page has left for
  somewhere else since. An advance takes a held page nowhere, to the next
  thread or to the list, however late the answer.

Tests. `web/shell.test.js` has a test for each rule and interleaving, and
`web/phoneback.test.js` runs app.js's own functions for the way back.
`TestShellTransitions` holds shell.css's transitions to app.css's,
`TestShellControls` the glass to the tokens, and `TestPhoneShell` the
document's links, forms and buttons. `TestShellWorkerBrowser`, in both
engines: a row, its thread and Back to where the list was; Archive to the
next thread and from the last to the list with its Undo; where the
controls sit, a view, and a search that arrives with its words. Each rule
was checked by breaking it.

### Known and accepted (3b)

- WebKitGTK ends its web process on a cross-document view transition, so
  its test opts the pages out, and the slide is checked in Chromium
  alone.
- Back to a shell that was dropped is a cut, not a slide: the rows come
  from the store after the page is first shown. Brought back whole, it
  slides.

## As built: 3c

Swipe to archive and pull to sync, to the contract above.

- **One finger, alone on the page** from its down to its lift: a
  `touchstart` that reports more ends the gesture, whichever finger came
  first and wherever it landed. And a gesture always ends: with the last
  finger off the page it can hold no more, and what is left of it is a
  cancel 100ms later (`LIFT_MS`, the shell's own wait for a click), unless
  the pointer's own end came in them; the next finger down, or its click,
  settles it at once. On the shell alone; the online lists count no
  touches.
- **One press.** touch.js's `Press` takes the widths of the page and of
  the row as it goes down (`room`), and without them, as on the online
  lists, is what it was. With them a finger that leaves the slop to the
  left swipes; `swipes` and `letsGo` are the two decisions, each pure.
  The speed at the lift is over the whole of the last 100ms, by the
  events' own times, with the time at rest in it: a finger that stopped
  before it lifted doesn't flick, nor one that rested and then moved back
  and forth. `hold` takes the swipe's four callbacks and ends one for
  whatever ends a press.
- **Where there is none.** A swipe begins only on a row that still stands
  (an archive by a key under the finger leaves nothing to swipe), and
  neither it nor a pull on an erased shell or a page not in sight. A row
  that stands and can't act is swiped, goes back, and the toast says why.
- **One Archive.** Letting go calls the sheet's `pick('archive')` with the
  row the finger went down on, so what it sends, its refusals and their
  words, its mark and its Undo are the sheet's.
- **The row** is its link, moved by `transform` alone over a span with the
  set's archive icon, which `[data-swipe]` fills past the limit. The
  unread dot is the link's now, so that it goes along. A row that goes
  back takes 200ms (none under Reduce Motion) and holds the page until it
  is there (`swiped`, in `holding`); the rows being drawn anew, the page
  hiding and an Erase have it back at once.
  A hold ending asks for the way out as well as the redraw, whatever else
  still holds that one. What the link bares takes no pointer: a tap there
  is a tap on the row. One let go past the limit is out of sight from then
  on (its gap closed, or `hidden` under Reduce Motion) and takes nothing
  until rows are drawn again, though its write is refused; nor does a late
  click open it, or any row leaving.
- **Clicks.** A swipe's own click is swallowed however the swipe ended: not
  another finger's, whichever came when, nor a key's. A lift, a tap's as
  well, is answered by one click and then forgotten. The click is of a lift
  on the row it is on: its own pointer's, or, when it names none of those
  (WebKitGTK's all name the mouse's), the last there. Not the earliest lift
  on the page: a swipe mostly has no click, and the tap after it would be
  taken for one. A swallowed click does nothing else: a tap that waits
  still goes. A touch cancelled, or the page hidden, has no click to come,
  and every lift is forgotten.
- **The pull** is shell-act.js's `Pull`: the touch that starts it, the
  page's scrolls and the lift, with nothing of the DOM's. At rest is 100ms
  without a scroll. A pull has the page (`holding`) from its first px
  until the page is back at its top, or a second after the lift, so no
  redraw or reload lands on the bounce. It begins and goes on only while a
  Sync would be taken and nothing covers the list (`pulls`): not as
  the page leaves, with a Sync's answer still out, nor under a sheet,
  whatever opened it. The lift looks at the distance once more, since the
  last scroll can come after it. Crossing 72px calls `resync`, the Sync
  button's listener until the button went (2026-12-20), so its refusals,
  its line and its 60 seconds are as they were. A sheet opening, a swipe, a second finger, `touchcancel`, the
  page hiding, an Erase and a retire each end it and take the mark back.
- **The mark draws itself** along its stroke from the stem's foot, the
  desk's clearing animation scrubbed by the finger (Jordan's choice of
  2026-12-20, "the mark alone", docs/phone-native.md "Ruled"). The marks
  the shell draws are base.html's `mark-traced`, the mark with each path's
  `pathLength` 1 (`TestShellMarkTraced` holds it to `mark`), dashed 1, so
  a `stroke-dashoffset` of 1 is none of a wall and 0 all of it. `drawPull`
  sets the offset on one element per scroll by one pinned statement, in
  hundredths, and leaves it unset at rest: the navigation row's mark
  (`#nav-mark`, at the row's right end; over the title, `#pull`, until
  2026-12-21, "As built: the navigation row") while there are rows, and
  with none the empty list's own mark, whose accent ink (`#ink`) traces
  over its faint copy. Whole at 72px, where `data-pull` on the root
  pops it (scale 1.08 at the middle of 320ms) until the pull ends.
- **The empty mark rides the page.** It was `position: fixed`, so a pull
  on an empty inbox dragged the heading and left the mark. It is
  `absolute` against the initial containing block now: the empty page
  doesn't scroll, so at rest it is where it was and where the launch
  image draws it (`TestLaunchColours`, `--screen-h`), which
  `TestShellWorkerBrowser` measures in both engines, and a pull takes it
  down with everything else.
- **While the Sync is out** (from `resync` until `syncing()` is null), the
  root's `data-mark` is `loop`, or `big` when the list was empty at the
  pull: the row's mark with `loop`, the empty mark's ink with `big`, one
  mark at a time, retraces in CSS with no script per frame
  (`stroke-dasharray: 1 1`, the offset 0 to -2 over 1.5s, `cubic-bezier(.45,
  0, .55, 1)`, infinite: it erases from the foot, then draws again). The
  line's words, "Checking … for mail…", go when the sync's do; the mark
  goes on until the retrace ends. (Until 2026-12-21 the line had a mark
  of its own that retraced, since the one over the title couldn't stay
  there with iOS not holding the page open; the row's is fixed.)
- **The answer.** shell-act.js's tide waits for the list after the sync:
  the answer is known once the sync failed (refused, no connection, held
  off with nothing queued, or its 60 seconds with no word of an end), a
  thread not drawn when the pull began has been drawn, a check-in begun
  after the sync ended has ended (shell.js tells it how: the list as the
  server has it, held under a finger, or unknown), or 4 seconds have
  passed (`ANSWER_MS`: a check-in follows a sync's end in half a second,
  and its snapshot is small). Then the retrace ends where the mark is whole,
  at the end of the cycle it is in, after one cycle at least. The row's
  mark then fades, whole (`fade`, 800ms, new mail or not). New mail, and
  the empty mark was the indicator: it pops once and fades as the rows
  arrive (`new`, 800ms). Otherwise the empty mark's ink fades (`done`),
  and only when a check-in found the list as it was does the line say "No
  new mail", for 2 seconds (`syncLine`'s `none`, passed in). A sync that
  failed, or an answer not known in time, says nothing more. A page
  leaving the front ends the tide with no answer, since a suspended page's
  animation and the clock part ways.
- **The last row cleared** by a write here (`mark` in shell.js, the marks
  leaving no row) has the empty mark draw itself as the desk's does
  (`data-mark="draw"`: the ink at the desk's 22%, 1300ms, kept drawn), as
  the row leaves. Not on a load or a refresh into an empty list. It ends
  with rows, or a Sync's motion.
- **Reduce Motion**: no retrace, pop, fade or draw (every rule keyed by
  `data-mark` or `data-pull`, and every one that runs a mark's animation,
  is under `prefers-reduced-motion: no-preference`, `TestShellMarkMotion`),
  and the tide ends as soon as its answer is known. The pull still draws
  its mark by the distance, and the line's words say the rest.
- `TestShellTextOnly` pins the statements that set a style by their whole
  text, and the node harness's elements take no other property or value.

Tests. `web/touch.test.js` has the decisions, `web/shell.test.js` each rule
and interleaving, each checked by breaking it. `TestShellWorkerBrowser`
swipes with the engine's own touches in both engines: short of the limit,
past it with its Undo, and up the page, which scrolls. WebKitGTK's driver
gives the view GTK's touch events, so the checks with a finger down that
only Chromium ran (a new build, a redraw and a retire, each waiting for
the lift) run there too.

**What only an iPhone can show.** Neither engine of the tests ever gives a
negative `scrollY`: there a drag down at the top is shown to sync nothing
and break nothing, and the pull's rules are the node tests' alone. Not
seen yet: the mark over a page really pulled (the row's since
2026-12-21), and the empty mark going with it; where iOS keeps the fixed
band under the status bar meanwhile;
how far a finger goes for 72px; whether the retrace's end lands whole on
the phone's own clock; the swipe beside iOS's own back gesture, and what
a flick takes.

## As built: the foot smoothed

Jordan's first launches of the shell on his iPhone (2026-12-21) found two
edges under the list: "Erase this phone's copy" and a link, "Open the
inbox online". Ruled in docs/phone-native.md ("Ruled", 2026-12-21).

- **The foot is gone**, its CSS with it. `main`'s bottom padding
  (`--under`) is still the room the floating controls need under the
  last row.
- **More in the inbox** is the list's last row when Inbox holds more
  threads than the snapshot does (its top-level `more`, which
  shell-list.js already validates): shell.html's one static link,
  `/?page=1`, the online Inbox's second page as its pager writes it
  (read.go `pageURL`, page 0 the first), and in the rows' own look, its
  word in the accent. shell.js `swap` shows it with the rows it draws
  (marks applied) only while there are some and `more` is true, so an
  Erase, an expiry, a retire or a write clearing the last row takes it
  too. A tap on it is `tapped`'s like any link's: `tri.listURL` passes
  it, and it leaves through `move()` (a write out, an Erase or an open
  sheet holds it, and with the connection in doubt a HEAD asks first).
  It shows what the server has now, which can differ from the saved
  copy's first page by what arrived since: the online page says what is
  there.
- **Erase this phone's copy** is the views sheet's last row, a group of
  its own in iOS's red, written in shell.html after the `phone-stations`
  template, so the online pages' sheet (`phone-sheets`) is unchanged.
  It shows where the foot's did: a stored copy, nothing retiring or
  erasing. Its taps come through the sheet's (`touch.armed`, so the press
  that opened the sheet presses nothing in it; shell-act.js `closing`
  asks shell.js `erasing` first). A tap on it closes nothing: the
  question ("Erase the inbox saved on this phone?") takes its place,
  laid out as iOS's two-button alert, Cancel focused. Cancel gives the
  row back, focused; the sheet closed by its backdrop, a drag or Esc
  drops the question; the question's Erase closes the sheet and runs the
  same `erase()` as before, with everything "As built: 2b" and "3a"
  said of it (it aborts a refresh write still open, the rows go once it
  is done, a failed one says so in the note and the sheet's row is back
  at the next opening, and from its tap no toast says mail's words). A
  refused Erase (the page already leaving) still closes the sheet, so
  the toast that says why is in sight.

Tests. `web/shell.test.js` has More's rule (drawn only with `more` and
rows, gone with them) and its way out through `move()`, and the sheet's
Erase (its visibility, the question in the sheet, Cancel, the backdrop,
the press-through, Erase closing the sheet, a failed one), each checked by
breaking it. `TestPhoneShell` pins the markup; `TestShellWorkerBrowser`
opens the sheet to erase in both engines and follows More in the inbox
to `/?page=1`.

## As built: the navigation row

Jordan's iPhone (iOS 26, 2026-12-21) showed the top of the large title
blurred by the glass at the top of the screen, and with rows a pull drew
two marks: one over the title, which seemed pinned to the drag and gone
at the pull point, and a small one beside the sync line, awkward under
the title. Ruled in docs/phone-native.md ("Ruled", 2026-12-21): iOS's own
geometry.

- **The navigation row** (shell.html `#nav`, `aria-hidden`) is iOS's
  large-title navigation bar: fixed under the status bar's inset, 44px
  (`--nav`), clear at rest. Over it, `#edge` declares the page's ground
  and paints nothing, so that WebKit leaves the blur out (docs/phone.md
  "The status bar and the safe areas"). `#mini`, the small title, is its ground: on
  `data-scrolled` (shell.js, unchanged) it shows, opaque, with its
  hairline, as before. The large title started below the row, out of
  the band iOS blurs under the status bar; since `#edge` took the blur
  away it starts at the inset, in the row, the mark beside it (`main`'s
  top padding is the inset alone). The opaque band behind the status bar stays
  (`body::before`). The row takes no pointer. It is the `bar` of the
  page transitions, as the online page's `#bar` is.
- **One mark, at the row's right end** (`#nav-mark`): where iOS puts a
  bar button, 16px in from the edge (and the right inset), 22px, a bar
  glyph's size, centred in the row, in the accent. It is `mark-traced`,
  `aria-hidden`, never pressable, and at rest none of it is drawn, so it
  never reads as a button. While there are rows it is the pull's mark
  (`drawPull`, the pinned `stroke-dashoffset` statement, now on it), popped
  at 72px (`data-pull`, on its wrapper, so the pop's transform and the
  retrace's offset are two elements' animations), and the Sync's
  (`data-mark=loop`, the retrace as before, ending whole at a cycle's
  end). Then it fades whole (`fade`, 800ms, new mail or not; the empty
  mark's `new` and `done` are an empty inbox's alone). A pull that draws
  it as it fades ends the fade at once, so the pull draws on a mark in
  sight; a touch that pulls nothing leaves the fade. A pull while the
  retrace runs draws under it, and the retrace shows: the Sync still out
  takes the pull.
- **The line** under the title keeps its words and loses its mark (its
  svg, its CSS and its retrace rule); a line with nothing to say still
  keeps its place, so the rows never move.
- **The empty inbox** keeps the big mark as its indicator (`big`): the
  row's mark stays undrawn there, one mark at a time. Its rest position
  (the launch image, `--screen-h`) doesn't move: it is placed from the
  page's foot, which the row doesn't touch.
- **The row is fixed**, so the mark isn't meant to move with the drag:
  a pull takes the page down from under a still mark at the top right,
  as iOS's own bar buttons stay while a list is pulled. Whether iOS
  WebKit keeps a fixed box still over its bounce is "3c"'s open question
  for the band under the status bar, unseen yet; if the row rides the
  bounce, the mark goes down with the page, which reads no worse. If a
  still mark reads as left behind, the alternative is a row that rides
  the page (absolute at the top, as the empty mark), which gives up the
  opaque small title once scrolled; not built.
- Reduce Motion, the holds, and the pinned style statements carry over
  from "As built: 3c": every rule keyed by `data-mark` or `data-pull` is
  under `prefers-reduced-motion: no-preference` (`fade` included). The
  online lists have the same row, from the same CSS, since 2026-12-22
  ("As built: the online lists' top").

Tests. `web/shell.test.js` has the row's mark drawn by a pull (the empty
mark at rest), the retrace ending whole and fading, new mail among rows
fading with no pop of the empty mark, a pull during the fade ending it,
and Reduce Motion's at-once end, each checked by breaking it.
`TestPhoneShell` and `TestShellMarkTraced` pin the markup (four traced
paths now: the row's mark and the ink), `TestShellGestures` what shows
the row, `TestShellTransitions` the row as `bar`. `TestShellWorkerBrowser`
measures the row at rest and scrolled in both engines: the large title's
top at the inset, the row 44px under it, the mark 22px,
16px in from the right, centred in the row, in the accent, undrawn and
under no finger, the small title shown only once scrolled with the mark
where it was. Chromium does it at a 59px top inset as well (the driver's
`screen` takes `top` now); WebKitGTK sets no insets. Neither engine draws
iOS's glass: the owner's iPhone showed the top sharp.

## As built: the online lists' top

The owner, 2026-12-22 (docs/phone-native.md "Ruled"): the online lists
take the shell's top, its floating controls and its pull. Their rows and
the swipe came next ("As built: the online lists' rows and swipe").

- **What is shared.** `phone-sheets.css` has the navigation row, the large
  title, the mark's motion and the floating controls, moved out of
  `shell.css`. `base.html` has `phone-nav-mark` and `phone-controls`, which
  `shell.html` uses too. `touch.js` has `Pull`, `pulling` (the listeners
  and the drawing), `whole` and `pastTitle`, moved out of `shell-act.js`
  and `shell.js`. What a pull may do, and what ends its mark, stay each
  page's own.
- **The markup.** On a list `phone-bar` is `#nav`, as the shell's, and
  `#bar` is a thread's alone. `#page` wraps `#head` (the title, a search's
  query, the sync line), `#accounts` and `#panes`, and is what a page
  transition moves. `#head` is outside `main.list`, which a refresh
  replaces.
- **A search** is titled Search, its query under the title. Scrolled, the
  small title is the query.
- **The sync line** says what the bar's did, in the same words. It keeps
  its place when empty, and a tap opens the sync details.
- **The pull** calls `syncNow`, as `R` does, so a spaced sync is worded as
  it was. The mark (app.js `startPull`) retraces until the asked syncs have
  ended, then ends whole and fades. An empty list's own big mark is drawn
  instead of the row's. No pull begins in the split, over an open dialog,
  while Clear runs, or while a sync asked for is out.
- **The holds.** `touchHolds` is true while the page is pulled down and
  while the mark moves, for 10 seconds from the crossing at the most, so a
  slow sync never keeps mail off the page.
- **The capsule** is on every list: Later on Inbox while attention is on,
  Inbox on every other view. With attention off, Inbox's is the views
  alone.
- **The split** (wider than any iPhone) keeps the row opaque with its small
  title, has no large title and no pull.

Tests. `web/phonepull.test.js` runs the pull, its holds and the small
title's rule; `TestPhonePiles` each list's top and controls;
`page-phone-sync` and `page-phone-top` in the hostile corpus a pull and
the geometry in both engines. No engine here draws a bounce, so how the
pull feels, and whether the row stays still under it, only the iPhone can
say.

## As built: the online lists' rows and swipe

The same ruling, 2026-12-22: a row of the online lists looks and swipes as
the shell's.

- **One set of rules.** `phone-sheets.css` has the rows, the swipe, the
  sections and Now's cards (plain rows since 2026-12-31), moved out of `shell.css`. What a row shows is
  its `.face`: the shell's link, a `<div>` in `list.html`'s `phone-row`.
  The rules name `li.row > .face`. `app.css` only takes back what
  the desk's row rules say. The row is a block and the grid is the face's,
  so the split's columns reach neither.
- **The preview** is the snapshot's snippet: `previews` (snapshot.go) is
  `snippetsOf` over the page's rows, from the same cache, cut at the same
  length. It is of the newest message that matched the list: what was sent
  in Sent, what was thrown away in Trash. It costs one `notmuch show` an
  account the first time and nothing after, until that account syncs. The
  page waits half a second for it at the most (`previewWait`). Each account
  is read on its own, and a slower read goes on without the page and is
  kept, so the next page has it. A row whose text didn't come has no
  preview, and the log says how many or that time ran out. The desk's and a client's lists read nothing and are the same
  bytes as before.
- **The why-line** was on Inbox's Now rows too, as in the shell, until
  2026-12-31. Later's and Noise's came off on 2026-12-26 (docs/inbox.md
  "As built: 5").
- **The swipe** is `touch.js`'s `swiping`, moved out of `shell-act.js`:
  the drawing, the way back and Reduce Motion. The shell and `app.js`
  (`startSwipe`) each say which row may be swiped and what taking it does.
  Online that is the row's sheet's Archive (`rowAct`), by the ids the row
  held when the finger took it, so the toast and Undo are the same. A list
  whose sheet has no Archive has no swipe (Trash, Spam). Where Archive
  takes no row off the list (Starred, Sent, All, a search) the row goes
  back and the toast says what was done.
- **The holds.** None begins in the split, during Clear, under a dialog or
  on a page pulled down, and no pull begins on a swiped row. `touchHolds`
  is true until the row is back, so nothing redraws under it. A list drawn
  anew, or the page hidden, ends one as nothing.
- **A taken row** closes its gap as the shell's does, with no second slide
  (motion.js `leave`). An Undo, or a refused write, draws it again as it
  was (`restore`).
- **The star** on the phone is the set's icon, there or not. The desk's
  small pop isn't drawn there.

Since the same day a swipe is the sheet's Trash on a row whose mail
usually gets that, here and in the shell, and the snapshot's rows carry
the word (`usual`): docs/phone-native.md "The swipe, by the mail".
`page-phone-swipe-usual` swipes one of each in both engines, and
`page-phone-swipe-stirred` one whose star is asked for and not yet answered.

Tests. `web/phoneswipe.test.js` runs the swipe over `touch.js` whole, with
its holds. `TestPhonePreviewIsTheSnapshots`, `TestPhonePreviewMessage` and
`TestPhonePreviewFails` hold the preview to the snapshot, to the list's own
message and to its bound. `page-phone-swipe` and `page-phone-swipe-trash`
in the hostile corpus swipe a row in both engines.
