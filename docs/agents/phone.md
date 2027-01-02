# The phone: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/phone`, the phone listener's side of `internal/web` (`PhoneHandler`, `notify.go`, `buzz.go`, `shell.go`, `touch.js`, `toast.js`, `notify.js`, `resume.js`, `shell.js`, `shell-list.js`, `shell-act.js`, `dialog.js`, `shell.css`, `phone-sheets.css`, `phone-worker.js`, `shell-worker.js`, `shell.html`), `checkin.go`, `cmd/pneu/phone.go`, `cmd/pneu/phoneqr.go`, `internal/control/phone.go`, `pair.js` and `web/pair.test.js`, `scripts/phoneshot`, `scripts/shellworker.mjs`, `.py` and `swcalls.js`, `web/shellworker.test.js`, `web/shell.test.js`, `snapshot.go`, and the phone's compose: `compose.html`'s card, `compose.js`'s phone half, `web/compose.test.js`'s phone tests, `web/card.test.js`.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- The phone listener (`internal/phone`, docs/phone.md "As built: steps 1
  and 2"; only with `"phone": {"port": N}` in a server's config, never a
  client's, and only with the control socket up and `phone/daemon.lock`
  held, from its start until `Close` has joined every admission and
  handler and control call and fenced the pairing file, within 5s of
  `Close` being called (it marks itself closing and cancels the
  listener's own I/O before taking any lock a stalled call could hold,
  and a control call returns at once once it begins), past which the lock is
  kept until the process exits: the commands decide "no daemon" only by
  taking that lock, never from a silent socket; and nothing is served,
  reloads included, until the pairing file and the first generation are
  read; a phones.json it can't read fails the start and lets the lock
  go, and a failed start answers the phone commands as phones off) binds this node's own
  tailnet addresses, reconciled every 10s, never a wildcard, and only
  while it holds a certificate for the name the user consented to
  (`phones.json`'s `consent`, written only by `pneu phone init` after it
  says the name goes into Certificate Transparency logs and gets a yes).
  The daemon asks tailscaled for a certificate (`tailscale.Cert`, the
  only call that reaches Let's Encrypt; never from a test, never for
  another name) only for that name while `CertDomains` lists it, outside
  any handshake, and serves it from memory only after `ParsePair`; an
  expiry, the name leaving `CertDomains` or the consent changing closes
  everything (a consent change within the reload, before its ack). It is
  `listening` only with a listener installed for the name (`phone-state`
  names it), else a closed code such as `bind-failed`. whois runs on the
  TCP remote address at accept, before a
  byte of TLS is read or written, and admits only a live record's node
  passing `peer.CheckWhoIs`, within the bounds (32 connections in all and
  8 a source address, taken at accept before whois; 8 a node, after it;
  each place given back once on every exit); then TLS 1.3, no session tickets, SNI exactly
  the name (`GetCertificate` and `VerifyConnection`), HTTP/2 or 1.1, a
  server write timeout (a timed-out write closes the socket at once).
  Its clock is the wall clock without Go's monotonic reading (it stops
  in suspend): every pairing deadline is made and compared on it.
  Leases run on `peer.Clock` as the peer listener's do (both clocks,
  from before the whois that grants them, a lapsed one closed by the
  sweep without whois, never renewed; an accept whose lease lapsed
  during its whois gets no TLS), and a wake (`Woke`, from the
  wake watch) closes every connection and ends every pairing in
  progress; a reload that then completes one of them answers
  `interrupted <name>`, and `add` says to remove and add again.
  Leases, the sweep, `Identify` (the same record in the live generation)
  and the registry are the peer listener's (a whois with no node at the
  address revokes at once; renewals 4 at once); a removal or any change
  to a record closes its connections, those still in their handshake
  (`pending`) included (but pairing completing, which carries them over
  as the paired record), and `phones-reload` is acknowledged only once
  they, and every connection revoked earlier, and their handlers are
  finished. A connection's name and node are
  set before it is shared and never change; anything else on it is read
  under the lock. Every goroutine the package starts and every control
  method recovers a panic and closes the listener, never the daemon;
  every lock there is released by a defer, and an admission's socket by
  a deferred cleanup until registration takes it. Logs carry fixed
  categories, record names, TCP addresses and route-table patterns, never
  a request's path or an error from crypto/tls or net/http's `ErrorLog`
  (they can quote the peer's bytes).
  `OPTIONS *` reaches the handler (`DisableGeneralOptionsHandler`, set
  on every pneu `http.Server`: the loopback one is `loopbackServer`,
  where net/http's own 200 would come ahead of the worker gate and
  Auth); what net/http still answers itself is listed in docs/phone.md, Q8.
  Every request goes through
  `web.PhoneHandler`: Host exactly `<name>:<port>`, one `Sec-Fetch-Site`
  field at most, saying
  `same-origin`, or `none` only on a GET or HEAD top-level navigation
  (`phoneSite`; same-site and cross-site never, navigations included),
  Origin exactly the listener's on anything but
  GET and HEAD, `Identify`, then the `__Host-pneu-phone` cookie (Secure,
  HttpOnly, SameSite=Strict, its SHA-256 the record's, constant time) on
  every route but the `Pairing` ones; a navigation without it gets the
  pairing form, the handoff page (a paired record and a live
  `__Host-pneu-handoff` cookie) or the signin page (a paired record:
  in a tab words alone, in the Home Screen app the pairing form), never
  a redirect, and never a link round that could loop.
  Every `phone.html` page links the manifest, so an icon added from any
  of them opens the shell. What the phone's
  system reads itself when the page is added, the Home Screen icon
  (`/phone/icon.png`) and the launch images (`/phone/launch.png`, its
  query closed), are the two routes served without `Sec-Fetch-Site` or
  on a `none` that isn't a page (each route's `HomeScreen` flag, and
  `PhoneHandler`'s own list of the two paths, as spelled; docs/phone.md
  "As built: the Home Screen icon" and "As built: launch"): iOS keeps
  what it read for good, so the pages link each by a hash of what makes
  it; never give a third route that. The one other request let in with no
  `Sec-Fetch-Site` is iOS's own check of a worker script
  (`phoneWorkerCheck`, `TestPhoneWorkerCheck`): only with the field
  absent, only past `WorkerGate` on its two paths, and only with the
  session; never `none` there, and never wider. A route is on the
  phone only by its own `Phone` or `PhoneOnly` flag, each one a choice
  docs/phone.md "As built: step 3b" names with its reason
  (`TestListenerRoutes` pins the three listeners' sets by name; never
  `/open`, the reauth routes or `/theme.css`; compose, reply, forward, `/send`,
  `/send/settle`, the outbox and `/addresses` are on it by
  docs/phone-compose.md, the three compose GETs as pages, `/send` answering
  JSON only there and only to exactly one Accept field, exactly
  `application/json`). Both `/img` routes are on it since
  docs/trackers.md 4d: its mail frames have the desk's one image policy
  on the listener's origin and its pages ask as the desk's do, `GET
  /img` an image load only (no `HEAD`, no `none` navigation; a path not
  its canonical one never a 200 nor a redirect that leaves: the
  handler's 404, the mux's 405 or the writer's fixed 500, docs/phone.md
  P3) and `POST /img` a same-origin mutation with the listener's Origin
  and cookie;
  there is no phone image mode to bring back (no `PartsOnly`, no
  `data-images`, no `partsOnly`). The phone's page (`Page.Phone`,
  `data-phone`) links no desk theme, ignores SSE `theme`, shows a reauth
  as `pneu account auth` at the server, and loads `resume.js`, which owns
  its one stream: on a load, a back-forward restore or a return from
  hidden it closes any stream, opens one, and refreshes or syncs nothing
  before that stream's hello, and a refresh armed while it was hidden
  waits for that hello too. Its controls are touch, not keys (`touch.js`,
  the floating controls, the views and search sheets, a pull, a held
  row's sheet, the thread's strip; docs/phone.md "As built: step 3c"): every phone-only rule is
  under `{{if .Phone}}` and `body[data-phone]`, and each control calls
  the function its key calls, so it sends what the key sends. A list's
  top is the shell's (`#nav`, `#head`), from the same CSS
  (`phone-sheets.css`); `#bar` is a thread's alone. A pull is a list's one
  way to sync by touch (app.js `startPull`, over touch.js `pulling`, which
  the shell's stands on too), and holds the list as a finger does
  (`touchHolds`; docs/phone-local.md "As built: the online lists' top").
  A list's rows are the shell's, from the same rules in
  `phone-sheets.css` (`li.row > .face`); a row's preview is the
  snapshot's snippet, read only for the phone's pages, within
  `previewWait`, and never a reason for a page to fail. A swipe left is
  the row's sheet's Archive, or its Trash where the row's mail usually
  gets that, through the same `rowAct`, only where that sheet offers
  Archive (app.js `startSwipe`, over touch.js `swiping`, which the
  shell's stands on too), and holds the list until the row is back. Which
  of the two is touch.js `swipeAct` alone, of the server's word (the
  row's `data-usual`, the snapshot's `usual`: `usualOf`'s, never a rule
  of the page's own) and the row's star, asked once as the swipe begins:
  the ground shows it (`data-act`, Trash on `--red`) and the lift does
  what was shown, never another (docs/phone-native.md "The swipe, by the
  mail"). Anything but the server's `trash` on an unstarred row is
  Archive, and so is a row the page may be behind on: online, one with
  a star, a read or an undo asked for and not yet answered (`stirring`);
  in the shell, one a write or an undo was asked of since the rows drawn
  were adopted (`stirred`). A new write that can change a row's star
  joins them. A swipe right is one step out (`swipeRight`), by
  distance and never a flick: a sorted row of Inbox, the shell's too, to
  Later and of Later to Noise, by `POST /attention` on that thread alone,
  never a rule, on grey; on Noise Spam, on ink; every other list takes
  none (docs/phone-native.md, the same section).
  The capsule (base.html `phone-piles`, docs/inbox.md "As built: 6B") is on
  every list; its second half is Later on Inbox, only with attention on,
  and Inbox on every other view; its menu half is the views opener
  (`openViews`), and Later's count in it and in the
  views sheet is the tube's, set by app.js `setLater` from hello and
  `status` and by nothing else; both are in the accent only
  while something in Later is unread (`data-unread`, the server's word,
  docs/inbox.md "As built: 6C"). The
  strip's four (More, Archive, Trash, Reply) keep their order on every
  thread; only the mark moves (`data-usual`, the server's word, through
  touch.js `usual`), and what left the strip (Star, Mark unread,
  Attention…) is the More sheet's (docs/phone-native.md "The strip, for
  the thumb"). Reply there is one action, no sheet: Reply All where the
  server's `data-reply-all` says it reaches more, else Reply; the More
  sheet has the rest, Forward included (docs/phone-compose.md, 9). Their
  icons are one set (base.html `phone-icons`, each a `station-ico`),
  cloned by touch.js `icon`: never one built in JS or drawn a second
  time in the markup (docs/inbox.md "As built: 3"). The desk's
  pages don't change with them (`TestHarnessThreadPage` pins both, a
  static file's pinned query left out). The phone's look is iOS's
  (docs/phone-native.md): its colours, type and shapes are tokens in
  `web/static/phone-tokens.css`, the one place a phone rule selects on
  `:root[data-phone]` (the phone's `<html>` carries the attribute too;
  the local inbox's shell links the same file, so it is declarations
  only, no `@import`, no `url()`); `--bg`, `--fg`, `--accent` and
  `--card` stay `#rrggbb` for the mail frame, and `TestLaunchColours`
  holds the launch images to the file. A phone rule takes a text size
  only from the type tokens (they follow the phone's Text Size through
  the root's `font: -apple-system-body`; nothing else sets a size on
  the root, and a typing field is never under 16px), a colour only from
  the tokens, a floating control's ground only from `--glass`,
  `--blur` and `--float-shadow`, and never `!important`. What the accent
  may say is SPEC.md's table ("What the accent says"): a new use is one of
  its rows. The sheet's,
  the toast's and the chooser's rules are in `web/static/phone-sheets.css`,
  linked by the phone's pages and the local inbox's shell, each one block
  under `body[data-phone]` that selects on the component's own names; what
  both scripts' dialogs need (`Arming`, `dialogKey`, `field`) is
  `web/static/dialog.js`. Neither is written a second time for the shell.
  The phone's list draws no cursor: the selection is state, drawn (`keyed`)
  only while a hardware keyboard
  moves it. A hard-wrapped plain-text body is unwrapped only on the
  phone and only when it is known not to be format=flowed
  (`textbody.go`; every byte still through `linkify`). A
  toast (desk, phone and shell) is drawn by `toast.js` alone, its fold and
  ring from the Undo's `until` (docs/phone-native.md "The toast folds"); the
  phone toast's Undo takes back its own entry by id, never the newest;
  a list, its sheets and the chooser aren't drawn again, nor the page
  reloaded, under a finger (`touchHolds`, `phoneReload`: a new reload on
  the phone goes through it); Tab is the browser's; Back steps through history only on this entry's
  `history.state.fromList`; and every remembered list URL made a link
  or fetched passes `tri.listURL`. Archive, Trash and Spam from a thread
  open the next thread of the list it was opened from
  (docs/phone-native.md "Archive opens the next thread"): a thread path
  from storage or `history.state` is navigated to, fetched or stored
  only if `tri.threadPath` returns it, at the point of use; the page
  goes on only by `location.replace`, never under a finger, an open
  sheet or a hidden page, and never without its undo entry stored.
  Transitions between a list and a thread are touch.js's
  (`pagereveal`, typed from the tap's handoff and the thread's pop
  record); tube.js's handlers return at once on the phone. A list that
  a tap on another list opened fades in where that one was (`switch`,
  docs/phone-native.md "Page transitions"): the tap leaves its note in
  `pneu:from` (`touch.viewNote`, `{at, view}`; only a list leaves one,
  never for the view it is on, and never by a second key), the page it
  names takes it out of the tab as it is read, and the fade waits while
  the root's `data-loading` says the rows aren't drawn. Its heading and
  an empty list's mark turn into the next list's (touch.js `swap`,
  `turn`, `settle`; docs/phone-native.md "The heading and the mark"): a
  note says only a heading in `HEADS`, never a query, and `settle` leaves
  the page as it was served. A slide stays a
  thread's: never type a list's arrival push or pop.
  `/events` there renews the listener's
  write timeout (`Hub.WriteWait`, `web.PhoneWriteWait`) before each
  write, so only a stalled write ends it. Exactly `POST /send` and `POST
  /outbox/{draft}` get read and write deadlines of their route's `Wait`
  before the body is read (`phoneDeadlines`, `phoneLongRoute`, named,
  never "any route with a long Wait"; docs/phone-compose.md section 6),
  only inside the mux (past the site, Origin and session checks), an
  upload's only once its draft id is valid, and a `Wait` no longer than
  `PhoneWriteWait` sets nothing; a controller that refuses is logged as
  which deadline was kept, a fixed line (`TestPhoneDeadlines`,
  `TestPhoneDeadlinesAfterAdmission`). Every other route keeps the
  listener's 30 seconds. Every phone POST needs the listener's Origin and
  every route but the `Pairing` ones the session (`TestPhonePostOrigin`,
  `TestPhoneSessionRoutes` sweep the table). `Checker` refuses
  `application/json` on a route with the `compose` class unless `Phone`:
  the desk's form and a client daemon's `Admit` never pass it. On the phone `/tag` refuses
  `thread=` and an undo without its id (the page sends the ids it
  rendered, one action one request, and past 500 sends nothing and says
  so: no batching), a `none` navigation reaches only a page or one of
  the two Home Screen routes, HEAD only a page, a static file, a part or
  one of those two, and `/sync` and a first pull's Retry
  take an account at most once per `PhoneSyncGap`, their answers saying
  what was queued and, with nothing, the seconds until it may be
  (docs/phone.md "As built: step 3b", review fixes). The phone's writer maps a phone
  route's `app` and `compose` to `phone-app` and `phone-compose` and answers only those,
  `phone-pair`, `phone-shell`, `phone-worker`, `phone-shell-worker`,
  `data`, `part-sandbox` and `static-svg`; `part-pdf` and any
  other class a fixed 500. `Checker` with `Phone` holds the phone's answers
  to the same mapping. Pairing's counts
  (`phone/pairing`, the daemon's own file) are written as reserved before
  a try is judged and its outcome before it is answered (an open try or
  a pairing without counts at start is over); codes, numbers, attempts, handoff tokens and session tokens are never logged or
  stored but as hashes, and only the session token's hash crosses the control
  socket. Pairing by QR (docs/phone.md, "As built: pairing by QR"):
  `add` prints the code only in the URL's fragment (and as text), which
  `pair.js` reads in the code's alphabet alone and takes out of the
  address, never submitting; Continue sets only the handoff cookie
  (`__Host-`, Secure, HttpOnly, Strict, Path=/, Max-Age 600) and a 303
  to `/phone/app/`, never the session; the one answer that sets the
  session cookie is `POST /phone/pair/handoff` (`PhoneOnly`, `Pairing`),
  for a handoff the daemon holds (at most four a pairing, ten minutes
  each, in memory only), the record paired with the session the attempt
  holds and the connection admitted as it. A handoff exchanges for the
  same session until a request carrying that session is first seen
  (`SessionSeen`, from the guard on every request with the session),
  which forgets the attempt; anything else (a form with any field
  included) is one fixed 410, the signin page, the handoff cookie
  expired. An attempt is forgotten, its session token with it, once
  nothing can use it (`attempt.end`: its last handoff's ten minutes, or
  `AttemptTTL` with no Continue), at the latest by the sweep, and a
  wake's lost pairing is named by a reload for `AttemptTTL` from the
  wake only. Only the handoff page's script sends that form, and only
  when `navigator.standalone === true`: against a session landing in
  the daily browser by accident, not against script in the origin.
  Nothing that can finish a handoff or a pairing is pressable in a tab
  without the script's say: on the handoff and signin pages every form,
  button, field and link is in the `.in-app` block, `hidden` in the
  markup, which only `pair.js` shows, only as the app; the `.in-browser`
  block is words; no `pair.css` rule sets a block's display
  (`TestPhonePairBlocks`). Continue never sets the session, in the app
  either: the server can't tell the app from a tab. `pair.css` copies
  the tokens it uses, each named beside it (`TestPairColours`).
  `phones.json` has push state's file discipline (dir 0700, files
  0600, `O_NOFOLLOW`, read strictly, generation and hash,
  `phones.lock` never replaced). Tests use `tailscaletest` (a fake
  LocalAPI and a CA), never the real tailscaled. phones.json carries
  nothing of resets: a pairing's reset count is the daemon's own
  `phone/resets.json` (resets.go), with subs.json's discipline and its
  unreadable case (Start goes on, resets refused, the file never
  written over), read once at Start, keyed by name and session hash so
  that a removal or re-pairing drops its entry where it drops the
  subscriptions. Its writes hold `rmu`, never `mu` (as the pairing
  file's hold `pmu` and subs.json's `nmu`): the live set is taken under
  `mu`, written under `rmu`, and published, and armed, under `mu` once
  the pairing is checked to be the one written for; Close fences it.
  The check-in answers it as the reset mark, `<16 lowercase hex>.<count>`,
  the hex the first 16 of SHA-256 over `"pneu-reset-mark\x00"` and the
  record's session hash, so it names the pairing, never its added time
  (`PhoneID.Reset`, "" while unknown, then the check-in's 503).
  `pneu phone reset` is one control call: the daemon refuses a record
  that isn't paired and a count that would reach 1,000,000, writes the
  count, and only once it is written arms `Clear-Site-Data` (cache,
  storage) for the next navigation with the session, in memory only; a
  failed write changes nothing unless the file reads back with the new
  count (a failure after the rename), which makes it live, arms, and
  answers the unknown outcome. No answer, a whole answer that is
  neither `ok` nor an `error` line, and a panic once the write has begun
  are `ErrOutcomeUnknown` (an `error` line is a refusal), and the
  command says the outcome isn't known and that running it again is
  safe; with no socket answering, that pneu couldn't be reached and the
  command reset nothing. It is not a sign-out (`remove` is). The
  handoff's exchange, the first time it hands a session to a browser not carrying
  it, arms the same flag through the guard (`ArmClearSite`, which the
  daemon honours only for the session the record is paired with now,
  and once while that record is live);
  an arm is held for its session alone (`TakeClearSite` gives it to
  that session only, and a generation whose record has another session
  drops it); the 303's `GET /phone/app/` takes it on its 200 (in a
  fresh icon no worker answers it; over an old shell, that shell finds
  no session and retires first). No
  pairing answer carries the header, a `Pairing` route never takes an
  arm, and the header comes only from the writer
  (docs/phone-local.md "As built: 1c").
  The phone origin has two worker scripts, the two routes with the
  `Worker` flag, each `no-store` and never `Service-Worker-Allowed`
  (docs/phone.md "The service worker" and "As built: step 5a";
  docs/phone-local.md "As built: 1a" and "As built: 1b"): `/phone/push/worker.js`, scope
  `/phone/push/`, class `phone-worker`; and `/phone/app/worker.js`, scope
  `/phone/app/`, class `phone-shell-worker` (`default-src 'none';
  connect-src 'self'`), which `shell.js` registers with `updateViaCache:
  'none'` and updates on every admitted load, as the worker itself does
  on every launch. `WorkerGate`, first in
  every listener's outer handler (ahead of the host check, `/open`, the
  phone's gate page and the mux's redirects), answers 404 to a request
  carrying `Service-Worker` unless it is the phone listener's GET of
  exactly one of those two paths as sent (origin-form, no query, not even `?`) with one
  `Service-Worker: script`; it names the two paths itself, so the flag on
  a third route lets nothing in. `routed()` refuses the header on every
  other route and each worker's route without it; `Checker` holds every
  answer to it by the gate's own rule, and each worker's class to its own
  route. The push script has no fetch handler and
  touches no network or storage (`TestPhoneWorkerScript` reads it);
  a click opens only `/` or an exact thread path on its own origin. The
  shell's script is the origin's one fetch handler, and answers only a
  GET navigation (mode `navigate`, destination `document`) to exactly
  `/phone/app/` and a GET, not a navigation, of a shell file at its exact
  `?v=` URL; anything else returns before `respondWith` with nothing of
  the request read, so mail, every mutation and every other request
  reach the server as with no worker. A page it controls sends it every
  request, whatever the path: `/phone/checkin` and `/phone/snapshot`
  pass because the handler returns before `respondWith` for anything
  not on its list, not because of the scope. The server writes
  its manifest into it per listener (`shellSet.workerScript`): each URL's
  SHA-256 and type, and the document's headers, made from the
  `phone-shell` class for that origin (less `Pneu-Instance`, with
  `no-store`), so the policy has one source; its version also hashes the
  script's own `phone-shell-worker` headers, so a new header on either
  reaches the phone as new script bytes. It installs a version only when
  every listed URL's bytes hash as listed (a failure part way deletes
  that version's cache), re-hashes each answer and sends it with the
  script's headers, never the cache's. A version is whole or not at all
  at every launch too: before answering the launch it checks the document
  and every file in its cache, fetches any that isn't there as listed,
  checks it and puts it back; whole, the document is the phone's. Not
  whole: with the server unreachable (every repair fetch threw) the
  launch goes to the network as it was and the worker stays; with the
  server answering anything but the listed bytes (any status, a redirect,
  other bytes) the worker unregisters its registration and passes the
  launch on, because WebKit sends that pass-through as a same-origin
  non-navigation fetch, so a phone without a session would get a bare
  403 at every launch while it stayed. A file that fails comes from the
  network under the same hash, written back, or is an error. Each launch
  navigation, answered or passed on, also calls `registration.update()`
  in `waitUntil`, errors swallowed, so a newer build is found without the
  page's script. No `importScripts`, eval,
  IndexedDB or other listener (`TestShellWorkerScript`,
  `TestShellWorkerManifest`; `web/shellworker.test.js` runs the script
  under node against fakes; `TestShellWorkerBrowser` drives it in both
  engines). The shell admits a launch only as the Home Screen app
  (`navigator.standalone`) with no referrer or its own origin's, reading
  nothing of its URL. Not admitted, its script draws, polices and
  registers nothing and never redirects: the document's static,
  mail-free fallback, shown unless the script marks the root
  `data-admitted`, is two blocks. In a browser tab (`navigator.standalone
  !== true`, the script's first act: the root's `data-browser`, and
  nothing else) it says how to add the icon, with no link; otherwise
  (the app not admitted, a rollback, a script that failed or never ran)
  a recovery line and "Open the inbox online" to `/`, which the user
  taps, never an automatic redirect, since the worker answered without
  the server seeing it. The script picks the block, not a display-mode
  query, so a failed script leaves the recovery line. It
  reloads on a new controller only when it had one at its start, and
  only with no finger down, no write out and no sheet open. An admitted
  launch checks in after its first paint (after a frame; a page loaded
  hidden, after a frame once
  first shown) and then at once on every return, at its event
  stream's hello, after a run of `view` events, a second after its
  last write ends, and, while it shows and what is drawn isn't what the
  server last said, again after a second, doubling to a minute (`owe`;
  with no connection, not until a return or a hello), one at a time, the
  store read again after a return and before it: `GET /phone/checkin`
  (checkin.go; `PhoneOnly`, `Pairing`, `data`, `application/json`,
  `no-store`, at its path as spelled with no query), which answers a
  session `{"version":1,"session":true,"reset":"<mark>","oldest":M,"snapshot":"<hex>"}`
  (the SHA-256 of the bytes `GET /phone/snapshot` would answer now, from
  the same function, `""` when it can't be built; docs/phone-local.md
  "As built: 2a") and anything else `{"version":1,"session":false}`,
  reads nothing else of the request and, without the session, nothing
  of mail, and so tells a node without a session only that it has none.
  The shell acts only on a well-formed answer from pneu (`basic`, not
  redirected, `Pneu-Instance`, exactly one of the shapes, a session's
  with `snapshot` or without, which it reads past; `readAnswer` and `decide`, which `web/shell.test.js`
  runs, with the whole script in a `vm` against fakes): the reset mark it
  recorded in IndexedDB `pneu-local` (store `meta`, key `reset`, only in
  transactions, the database never deleted) is current; another mark, a
  string compared for equality, no session, its `SHELL_NUMBER` under
  `oldest`, or a rollback (the check-in and the shell's worker script
  both a 404 from pneu) retires it; anything else removes nothing.
  `oldestShell` never passes the shell's own number
  (`TestShellNumber`). `data-checkin="current"` says what the latest
  check-in found. Retiring is one routine: the copy, then, once the
  register and update chain in flight has settled, the shell's
  registration alone (the push worker's stays; the registrations listed
  again only when `unregister()` answered false), the `pneu-shell-*`
  caches (listed again after: that catches a cache made up to that
  moment, not one made after), the recorded mark last (a committed
  transaction, not read back), then `location.replace('/')` once, never
  under a finger; a failed step stops it there, nothing is consumed, a
  retire that stopped part way is finished by the next admitted launch
  of a shell (on a rollback server there is none: what is left then is
  caches and a mark with no mail in them, and the fallback link), and
  once it has begun the page registers, updates and checks in no more.
  The list in the shell (docs/phone-local.md "As built: 2b") is Inbox's
  first page from `GET /phone/snapshot` (snapshot.go; `PhoneOnly`, the
  session, `data`, `application/json`, `no-store`): rows, folds and
  their bounds, never a part, an image, an address beyond the row's
  senders, or a clock, zone or request value. Each row carries up to 240
  code points of the newest matched message's plain text (`snip`), kept
  on the phone for at most 7 days, and what a swipe does to it (`usual`:
  one of `usualOf`'s two words on a sorted row that can be acted on, `""`
  on an unsorted one, and on a heavy one either). The page reads the check-in's
  `snapshot` key, the hash of the bytes that route would answer now.
  Three things are separate, and the line under the title says each
  (and nothing, its place kept, while rows proved in the last five
  minutes are saved and the check found nothing wrong, or are stored
  and their check hasn't answered yet: a line the answer would take
  back isn't said, but once it has named other rows, `behind`, it is;
  and whatever it says shows only once it has been there 400ms,
  shell.css `line-in`):
  what the latest check-in proved (`data-copy="proved"` only while its
  hash is the drawn rows' sum, or the rows were fetched since; once a
  check-in answers another hash they are `stored` until a refresh proves
  them again), what is saved (the copy in `pneu-local`'s `meta`), and
  what is held only in memory (a snapshot drawn for this load when the
  store can't take it or the mark isn't recorded, which the line says).
  The copy is that snapshot's bytes under `copy` (`{text, proved, sum}`,
  nothing else), beside `erase`, the erase generation, and `reset`, the
  mark; no other key. sessionStorage holds only the six keys the
  online pages share (the undo stack, a toast in hand, the last sync's
  time, a tap's handoff, a thread's pop record, the shell's own flag),
  which retiring removes. Only a complete snapshot
  (`failed` empty) is stored. One refresh reads `erase` once, before its
  check-in, and every write of that refresh (the copy, `proved`, the
  reset mark) compares it inside its own transaction, so nothing
  answered after an erase puts back what it erased; a write, a renewal
  and the erase of a bad copy also compare the whole record read (bytes,
  `proved` and `sum`), so which write landed last decides, never the
  phone's clock, and a refresh that finds the record changed reads the
  store again and draws what it holds. Everything drawn or waiting under a
  hold carries the generation it was made under, and is dropped when
  the store says it moved. Each store operation and the digest end
  within 5 seconds, each fetch (its body included) within 20, with late
  completions ignored; a body is read to its bound and no further.
  Erasing is one transaction (delete `copy`, advance `erase`), the first
  step of retiring and "Erase this phone's copy", which first
  aborts any refresh write still open; its rows go when it is done, and
  a failed one says so and keeps the rows and the button. That button is
  the views sheet's last row, the shell's alone (in shell.html after the
  `phone-stations` template, so the online pages' sheet doesn't change by
  a byte), shown only while a copy is stored and nothing retires or
  erases; its taps come through the sheet's own (`touch.armed`,
  shell-act.js `closing`, shell.js `erasing`), a tap on it closes nothing
  and puts its question in its place, Cancel gives the row back, the
  sheet closed any other way drops the question, and the question's Erase
  closes the sheet and erases (docs/phone-native.md "Ruled", 2026-12-21). After it the
  load fetches and stores no copy, and still checks in and retires. A
  copy proved more than 7 days ago, or more than 5 minutes ahead of the
  phone's clock, is erased unread and never drawn, and rows drawn leave
  the screen at their 7 days by the clock alone, whatever the store
  does; a storage failure is never an erase and never shows mail as
  current. `shell-list.js` validates the whole snapshot before anything
  of it is stored or drawn, on read as on write: exact keys, the
  server's bounds and word lists (`TestShellListWords` holds them to the
  server's), and the relationships the producer keeps (sections and
  levels, deciders and why-lines, one row per thread, usable and unique
  ids, canonical fold counts, no lone surrogate, a `ts` a Date can
  hold): a check of the producer's rules, not a second producer. Each
  row's `url` is the one it builds from its account and thread, each
  fold's `href` `/later` or `/noise`; one bad field rejects it all. Of
  the folds only Later's count and whether any of it is unread are ever drawn (the capsule's and the
  views sheet's, as text, set where rows are adopted), never a fold's
  authors nor a link from one. It
  builds the rows off the document with `textContent` and created
  elements, icons cloned from shell.html's `#icons` template, and puts
  them on the page in one step; rows that won't build change nothing
  drawn. Under the rows, "More in the inbox" (shell.html's one static
  link, `/?page=1`, the online Inbox's second page) shows only while
  rows are drawn and the snapshot's `more` says Inbox holds more. No `innerHTML`, `outerHTML`, `insertAdjacentHTML` or
  `document.write` in any of its own scripts, no URL set as a property, no style but a
  swiped row's `transform` and a pulled mark's `stroke-dashoffset` (in
  hundredths, unset at rest), both touch.js's, each by a pinned statement,
  and every `setAttribute` one of a pinned list (`TestShellTextOnly`,
  and the node harness's elements refuse anything else). Opening the
  list asks for no thread, body or part. Every way off the page (a row,
  More in the inbox, the capsule's Later, a view, a search, a new worker's reload) is `move()`, which
  waits for a write out, an Erase and an open sheet and asks for the page
  with a HEAD first when the connection is in doubt; a second way out is
  a bug (docs/phone-local.md "As built: 3b"). A swipe left on a row is the
  sheet's Archive, or its Trash by the row's `usual` (`swipeAct`, as the
  online lists'), and one right Later, through the same `pick`, never a
  second way to `/tag` or `/attention`. touch.js's `Press` decides once what a finger on a row is (tap,
  hold, swipe or nothing), on the shell's rows and the online lists' alike:
  a gesture has one finger, alone
  from its down to its lift, always ends within 100ms of the last finger's
  being off, and swallows its own click alone: a click answers one lift on
  its own row, a tap's too, and a swallowed one does nothing else. A swipe
  holds the page until its row is back; a row let go past the limit is out
  of sight, and takes and opens nothing until rows are drawn again. Neither
  gesture is taken on an erased shell or a hidden page, nor a pull while
  the page leaves or under a sheet. A pull is the shell's one way to
  Sync (shell-act.js `resync`; there is no button, docs/phone-native.md
  "Ruled", 2026-12-20), read from a negative `scrollY` and never from a
  scroll prevented, and holds the page until it is back
  (docs/phone-local.md "As built: 3c"). Its motion is the mark's alone:
  drawn by the distance, then CSS keyed by the root's `data-mark` and
  `data-pull` (shell.js `moved`, from shell-act.js `look`), all of it
  under `prefers-reduced-motion: no-preference` (`TestShellMarkMotion`);
  one mark at a time: with rows the navigation row's (`#nav-mark`, at its
  right end, `aria-hidden`, never pressable, nothing of it drawn at rest),
  with none the empty mark's ink; the line under the title has no mark;
  the empty mark of Inbox, Later and Noise is also a dial between them
  (touch.js `dialing`, on `.dial`, a round of its own in the body, shown by
  CSS while the list is empty; docs/phone-native.md "The empty mark
  turns"): it leaves as a tap on the view does (`noteView`,
  `page.visit`), holds the shell's page while it turns, and is never the
  only way to anything;
  a retrace ends only where the mark is whole, and the line says "No new
  mail" only for a check-in that found the list as it was
  (docs/phone-local.md "As built: the navigation row"). From a way off the page being taken until the page has
  gone or stayed (`going`: ten seconds, or a return to the front) no
  write, Erase or reload starts, but a newer tap may. `/phone/app/` is
  only ever a place to go back to: it passes `tri.fromURL`, never `tri.listURL`,
  and is never fetched into a page. An old icon (start_url `/`) goes on
  to it: the server marks the page `data-launch` only for the phone's
  `GET /` with no query, `Sec-Fetch-Site: none`, a navigation, the
  session and a shell (`Page.Launch`), and `resume.js` in the head
  replaces it with `tri.SHELL_PATH` only when marked and
  `navigator.standalone === true`; a same-origin way to `/` is never
  marked, so never a loop. The floating controls' capsule and
  sheets are base.html's templates (`phone-piles`, `phone-stations`),
  static in the shell, with no query and no Notifications, and no count
  in the document: Later's, from the snapshot, is written as text at run
  time into the empty targets the template leaves. Where the row can't
  hold the whole capsule beside a search of at least `--control`, the
  capsule gives up its number, never a control its target
  (`@container controls`, asked at the real Text Size and insets, never
  a viewport width; docs/inbox.md "As built: 6B"). Each glass surface
  has a view-transition name of its own (the capsule's is `views`, on
  `#piles`, not its halves), since a named ancestor leaves its glass
  nothing to blur. A held row opens the online list's own sheet
  (`shell-act.js`, docs/phone-local.md "As built: 3a"), and what it sends
  names only the ids the snapshot carries, never `thread`. A row acts
  only while its bytes are vouched for: fetched, or their sum answered by
  a check-in, sent since the page last came to the front;
  never from the saved copy alone, and not after an Erase. A write is a
  mark in memory over the rows, never in the copy; a refresh a write or
  an undo overlapped stores and draws nothing (a copy on its way in is
  aborted), bytes that are adopted end every mark, and until some are, no
  other stored record is drawn, nor after that the one the store held
  before them, until it holds other bytes or they are no longer drawn
  (`older`). Only an answer's body says whether it was written; nothing but a `locked` is sent twice, within the one 40
  seconds. An Erase stops no write already asked for, nor the toast's
  Undo, but from its tap no toast says mail's words. An Undo crosses a
  new worker's reload in `pneu:flash`, without the subject. Nothing is
  redrawn while a finger (or the click its lift may bring), a swiped row
  on its way back, a sheet, the chooser, the erase question or a leaving
  row holds the page. A page never shown opens no stream, asks for no sync and
  takes no toast. The shell's document stays mail-free and the same
  bytes for every phone.
  The
  WebKitGTK rig keeps its website data persistent, under the test's
  temporary HOME, as a Home Screen app's is. The
  desk's page unregisters every registration; the phone's
  (`notify.js`, or app.js on a phone page without it) and the shell's
  (`shell.js`, admitted) unregister every one that isn't exactly one of
  the two pairs, each script at its own scope, in every populated slot,
  each awaited (`link.unregisterAll` on the pages), and the pages say
  what happened: removed only on a true answer. The pairs are one line,
  `WORKER_PAIRS`, in all three (`TestWorkerPairsAgree`), so a page at
  `/` never removes the shell's. A subscription comes in only through `ParseSubscription`
  (`/phone/notify/*`, `PhoneOnly`), and a new or changed one is only
  pending until `pneu phone confirm` takes the six-digit number its one
  notification carried (no mail in it; three wrong or ten minutes
  discard it, a spent one refused before any comparison; the number
  never logged, stored only as a salted hash). The command reads no
  file: the daemon describes the pending version and when the pairing
  last confirmed one (kept through off), the command says it and asks
  a yes for anything but a first, and each number names that version;
  the daemon refuses any other untried. A wake cancels every send and
  discards every pending number, as it ends pairings, and a start
  discards every pending one on file (another process's is never
  confirmable; refused in memory if the discard can't be written).
  Nothing writes subs.json once `Close` has begun (`nclosed` in
  `saveSubsLocked`). Once the number is sent, any answer short of one,
  a lost or late reply included, is `ErrOutcomeUnknown`, and the
  command names the version `pneu phone list` shows. The number proves the
  notification reached the phone's screen, not who asked for the
  subscription: script in the phone origin can relay its own device's
  number into a notification on the owner's phone, so the confirmation
  doesn't hold against it, and what that gains is notifications after
  the script is gone, until they are turned off or the phone removed
  (docs/phone.md, "Accepting a subscription"). `phone/subs.json` is the
  daemon's own, with `phones.json`'s file rules, refused whole past its
  cap and never written past it; a pairing's record (versions, the
  30-second gap, 10 new pending a UTC day, the last confirmation)
  lives as long as the pairing, a last time or day far ahead of the
  clock bounded. Its format carries a version, and any format change
  is a new one; a build reads only its own. Every send, the terminal's test included, is in a registry
  by pairing and version until it has finished; a removal or re-pairing
  deletes the phone's subscriptions and cancels and joins its sends
  before the reload's ack, a reload repeated after a timeout included,
  and `Close` joins them all. Before every transmission, each retry
  included, the phone's node must be current in tailscaled and pass
  whois, and then the send's pairing and version must still be live;
  a confirmation's TTL is what is left after those checks. No page can trigger a send; `pneu phone test` is the
  terminal's. Endpoints, keys, the VAPID key and numbers never reach a
  log, the control socket, status.json or a page (the phone's own state
  carries none of them). The corpus checks both workers, push and the
  shell's, in both engines in a real-time load of its own
  (`harness.html?only=workers`).
  What buzzes (`internal/phone/buzz.go`, `ledger.go`; docs/phone.md
  "As built: step 5b"): mail and an account going sick, only to a
  pairing's *active* subscription, never a pending one. Mail is queued
  only by attention's `OnBuzz` (a pass's first verdict that
  `Verdict.Buzzes()`: arrived, by rule, at now, verified; never a
  user's or a model's), and at each transmission, after the node and
  pairing checks, `Config.Mail` (`web.Server.Buzz`) reads it again,
  its last reads the message's own: notmuch's `tag:inbox and
  tag:unread` on the id, then `attention.Engine.BuzzCheck` (under the
  account's lock: healthy and sorted, `Buzzes()`, `Files` the names
  notmuch gave, `Rev` the current rules'); anything else sends
  nothing, and `current` is checked again after that build.
  Sickness is queued, in order, from gmi's `OnSynced`/`OnAuth` and
  each minute (`AccountStatus`, `sicknessOf`: reauth, unauthorized, or
  every sync failed for 30 minutes from the first failure seen awake,
  on a pulled account; a state left since stops its sends) and sent
  only on a transition from the
  account's last recorded state (`ok` included), at most three a UTC
  day an account, carrying its name and fixed words. `Arrived` and
  `AccountStatus` only queue (bounded, `bmu`, never held with another
  lock); one dispatcher reserves each send durably, `buzzed.json` by
  (pairing, version, account, message hash: once a device, ever, kept a
  week, 4096 at most) or `sick.json` (each account's last transition
  and its sends), with subs.json's file discipline and versioned
  formats, before the send starts; a reservation with no outcome is
  "may have been sent" and nothing in a ledger is sent again. Sends
  are registered jobs as the confirmation's (removal, re-pairing, a
  wake, `Close`, turning off, a confirmed replacement and a 404/410
  cancel and join them; a wake generation stops what was queued before
  it), at most 8 in flight, 64 arrivals queued; past either an arrival
  is dropped and logged as a count. P11: 201 accepted, 404/410 deletes
  the active subscription, 401/403 once more then broken, 400 broken,
  413 dropped, 429/5xx and `webpush.CodeNotSent` (provably never
  written) retried within the hour from the reservation; no answer once
  the request began to go out (`CodeNetwork`) is `unknown`, never
  retried. Payload:
  sender's name, subject (plain, bounded), the thread's path, the
  unread threads at now as badge; tag per message (a retry replaces
  itself, another message alerts), `Topic` `Key.Topic(account,
  thread)`, `Urgency: high`. Logs name the phone and the account,
  never a sender, subject, message-id, path or endpoint; status.json
  gets nothing; `pneu phone list` shows when one was last accepted.
- The card (docs/phone-compose.md, section 8; "As built: piece 2") is
  `compose.html`'s `card` template under `{{if .Phone}}`, its CSS under
  `body[data-phone] main.card`; the desk's compose page doesn't change
  by a byte (`TestHarnessThreadPage`, the list goldens,
  `TestDeskComposeGolden`'s pinned `/compose` and `/reply`), and its
  CSS keeps the phone's rules (`TestCardCSS`). The card has no
  bar, no strip and no compose button (`Page.Compose`,
  `TestPhoneComposePages`). Send and the paperclip are `type="button"`:
  nothing on the card is a submit, its `submit` is always prevented, and
  Ctrl/Cmd+Enter and Escape do nothing there; no keyboard shortcut
  sends, only a press of Send. The
  picker has no `accept`; a pasted or dropped image is a file, never an
  `[image: …]` line. Its icons are the set's (`phone-ico`), as are the
  list's compose button's and the strip's Reply; its sheets are
  `touch.sheet`, whose `pick` fires only for a word in `VERBS`.
- The phone sends by fetch (`postForm`: URL-encoded, `redirect:
  'error'`, `Accept: application/json`) and reads only the states
  piece 1's table names (`answer`; `dest` only as a thread path, a
  not-sent `id` only as a pneu id). Before the fetch the draft takes
  `pending: {id, at}` in one write with `sent`, read back
  (`persistPending`), or the send doesn't go; the desk's sessionStorage
  marker is never the phone's. A draft with `pending` opens inert and
  is never saved over while it is (a settle elsewhere may have cleared
  it); only a terminal answer (`terminal`: sent, sent-no-copy, maybe,
  changed, not-sent) clears it, through `afterAnswer`, and only
  while the stored draft still has the key, the id and the `pending.at`
  asked about (`matches`). A 4xx refused and a duplicate to the card's
  own send restore the draft as it was before it (`refusal`); a 5xx
  refused and a closed are settled; to a settle none changes anything.
  The page never mints an id: a new one comes only in a settle's
  not-sent. The draft's files stay in its `box` (its first id's hex,
  kept in the draft, sent as `outbox`; docs/compose-files.md) whatever
  id it goes under. Every write and deletion of a draft, by any phone
  page, is compare-and-write over the version the page last read or wrote
  (`putDraft`, `removeDraft`; `stamp`: nonce, id, sent, idAt, pending
  and `rev`; `nonce` is minted when a draft is stored where none was),
  and on the phone runs inside the `pneu:drafts` Web Lock (`draftLock`),
  reading the draft again inside it; without Web Locks Send refuses
  (`NO_LOCKS`), and a form over `MAX_FORM` (= `maxSendBody`) is refused
  before pending. The desk's drafts are the last writer's, as before
  the card (no rev, nonce or lock; docs/phone-compose.md, third review,
  6). A card keeps its unsaved edits only over the same
  nonce unsent, and takes the stored draft whole when another page
  changed it or a settle answered for a version it wasn't showing. A
  card reconciles on `storage` for its key, on each return, and back
  from the cache behind its own queued saves; Send sends only the
  version and form the tap saw (`sendAsk`), Delete Draft deletes only
  the version and box its sheet opened on (`sheetAt`), and a refusal on
  the card itself saves what the tap took off the autosave. A draft its
  card deletes takes its id's box for the next. Nothing
  writes a discarded draft, a deleted card back from the cache leaves,
  and once a send has been tried no quote lands. Only the latest ask of
  the files held, for its own outbox, counts.
- Settling (section 4) is `Settler`, run by app.js at each hello of the
  page's stream on every online phone page; the shell settles nothing
  and reads no localStorage. One settle per draft at a time, each ended
  at `SETTLE_MS`, one ask again waiting, both the attempt's: an answer
  for an attempt the draft has left is dropped and the current one
  asked at once; `sending` again after
  `AGAIN_MS` only while the page shows and only for that attempt (a
  timer the draft has left asks nothing and holds nothing back), `AGAIN_MAX` posts per id and
  `pending.at`, the cap checked before each, then told maybe once with
  nothing cleared (shown even over Sending…), and every count reset on
  a return; a transport error,
  a 503 or a page not pneu's changes nothing. A settle's terminal
  answer retires the card's own fetch. `openCard` goes only to a
  card's path (`touch.cardPath`) on the page's origin, and the desk's
  `#sent` handler never runs on the phone. A draft past `sentBlock` is maybe without asking.
  Nothing in the settle path posts `/send` (a test reads the source for
  it); a send starts only from Send's tap. Not while the card's own
  fetch is out and the page has stayed visible (`busy`).
- The card's motion is touch.js's `rise` (the tap's handoff in
  `pneu:from`, `{at, card, back}`, naming this card's path and query
  within `FROM_MS`) and `fall` (the card's record in `pneu:pop`, `{at,
  fall}`, naming the page it leaves for within `POP_MS`); app.css and
  shell.css carry the same transition rules (`TestShellTransitions`).
  The shell's compose button is a way off the page through `go`, to
  `/compose` alone, and writes no handoff (`TestWorkerPairsAgree` pins
  shell.js's `go(` count).
