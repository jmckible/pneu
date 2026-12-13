# pneu — working notes for agents

Gmail-native mail client for Omarchy. README.md is the pitch, PLAN.md is the design
and build order; this file is the working contract. Read PLAN.md before touching code.

## Shape

- Gmail is the backend. lieer (`gmi`) syncs each account into a maildir, one
  notmuch database per account indexes it, a Go server on 127.0.0.1 renders it at
  `pneu.localhost`, and `pneu open` shows it as an `--app` window of the default
  browser. Mail moves only through `gmi`, and only the server runs `gmi`
  unattended. pneu itself talks to Google only for the optional push sync
  (`internal/google`, docs/push.md): on a server where it's set up, the
  daemon and the push commands, three fixed API hosts, to learn *when* to
  sync, never mail.
- The Omarchy integration lives here, generic: the shell plugin (`manifest.json`
  at the root, because `omarchy plugin add` clones the repo; `shell/BarWidget.qml`),
  and under `install/` the systemd unit, desktop entry, and theme-set hook. A
  user's own layout — scratchpads, keybindings, window rules — does not; the
  widget's `command` setting is how a layout takes over the click, and its
  `style` (Default | Minimal) how a sparse bar drops the idle mark. A layout
  that mounts the widget itself must hide the mount on the widget's `shown`,
  not `visible`: `visible` reads false under a hidden parent and never recovers.
  `omarchy plugin validate .` must pass, and it refuses a symlink anywhere in
  the repo. The widget draws its icon from `brand/pneu-mark.ttf` (a hinted
  glyph, like the bar's own icons), so a plugin packaged without `brand/`
  must carry the font. The shell doesn't reload a changed widget; run
  `omarchy-restart-shell`. The widget's decisions (status.json v1/v2,
  staleness, the link, the menu, the tooltip) are `shell/status.js`, plain
  JS the QML imports and `node --test shell/status.test.js` runs;
  `shell/test/` loads the real widget under Qt 6 against stand-ins for
  the shell (`QT_QPA_PLATFORM=offscreen /usr/lib/qt6/bin/qmltestrunner
  -import shell/test/imports -input shell/test`; `/usr/bin/qmltestrunner`
  is Qt 5 and fails silently). Every Text is `Text.PlainText`, every
  string from the file goes through `clean()`, enums are compared or
  checked as own properties (never `table[value]`), and the menu runs only
  `status.js`'s fixed argv through `Util.execArgv` (no shell), chosen by
  item id: nothing from status.json ever reaches a command (R1, R14).
- One binary: `pneu` (or `pneu serve`) is the server; `pneu open` waits for it,
  sends `launch` over the control socket (a sync on every account), and
  launches or focuses the window through `omarchy-launch-or-focus-webapp`
  (pattern `pneu.localhost__open`, the class minus browser prefix and profile);
  `pneu gmi <account> <args>` is the manual lieer run (below);
  `pneu account add|auth|status` sets an account up (INSTALL.md step 5),
  and on a client runs on the server over SSH (below);
  `pneu push init` and `pneu account push <name> [--reconsent|--off]` set
  up push sync (INSTALL.md "Instant mail"; below), the same way;
  `pneu peer add --stdin|list|remove` pairs other machines' clients (below);
  `pneu phone init|add|list|remove|reset|confirm|test` sets up and pairs
  a phone and confirms and tests its notifications, at the server's
  terminal (a client refuses with the SSH command; below);
  `pneu client pair <ssh-target>|unpair` makes this machine one (below);
  `pneu agent [-print]` and `pneu reset-window` are the bar menu's Fix with
  agent and Reset window data (docs/client.md "As built: step 6"; the
  reset closes only pneu's app windows, says to quit the browser for any
  other pneu tab, and stops when a browser window's title shows pneu).
  `pneu update [--check] [--yes]` updates this machine from its own
  checkout and the remote and branch `pneu source set` recorded (either
  mode; docs/client.md "As built: step 7"), and `pneu version` prints the
  build (`pneu <revision>`), which update's smoke check reads.
  Commands printed for the user quote the SSH target (`config.ShellWord`),
  and printed ssh commands carry the safe options (`config.SSHHint`). All
  read `~/.config/pneu/config.json`; there are no built-in accounts, and
  `pneu account add` is what writes it. A config with `server` (a client's,
  docs/client.md) makes `pneu serve` the client daemon; with `accounts` or
  `peer` as well it is refused.

## Code rules

- Go stdlib only: `net/http`, `html/template`, `os/exec`, hand-rolled SSE. No
  MIME library (`notmuch show` is the parser), no HTML sanitizer (DOMPurify in the
  browser). A dependency needs a reason written in the commit.
- Every notmuch and gmi call goes through the CLI (`--format=json`), never bindings.
  Select the account's database with `NOTMUCH_CONFIG`; the database that answered
  is the account. Retry notmuch writes on "already locked" — Xapian has one writer.
- Tag actions take the message-id list the view rendered, never `thread:X`.
- Frontend is server-rendered HTML plus vanilla JS. Vendor JS locally (DOMPurify
  and marked included, each with a `*_VERSION` provenance file); no CDN, no
  bundler, no framework.
- Sanitized mail renders only inside a sandboxed `iframe srcdoc` with its own CSP.
  `allow-same-origin` is fine; `allow-scripts` never is — the sandbox is the
  script wall. Never inject message HTML into the app document. Any change to the sanitizer,
  sandbox flags, or CSP is verified against the hostile corpus before merge,
  in Chromium and in WebKit (the phone's engine): `go test ./testdata/hostile`
  runs both, WebKit headless in namespaces of its own that reach nothing but
  its loopback (testdata/hostile/README.md), and skips an engine that isn't
  installed. A page on the phone listener renders every mail frame
  parts-only (`Page.PartsOnly`, `data-images="parts"`, mailframe.js
  `partsOnly`): `img-src` this message's parts and `data:`, no `https:`, no
  click-to-load, the origin the listener's own (`Server.origin`), never a
  scheme source (docs/phone.md "As built: step 3a"). An attachment's frame
  names its own message's parts, from its server-rendered link, on the
  desk too; with no valid prefix the phone's names `data:` alone, never
  `/part/`. The corpus records a check an engine can't run as skipped,
  never passed; run.sh pins each engine's exact inventory of skipped
  (case, check) pairs and fails any case with a recorded failure.
- Attachments (docs: SPEC.md, Thread page): the server picks each one's viewer
  kind (`attach.go`, `data-view`) from the same effective type `/part` serves,
  so the two agree. HTML attachments and Markdown render through
  `renderMailFrame` like a body; Markdown is parsed in the browser by vendored
  marked (Go's stdlib has no Markdown, and this way its output goes straight
  to DOMPurify). Everything else the viewer builds with textContent. `/part` never
  serves an active type: SVG is `image/svg+xml` only to `Sec-Fetch-Dest:
  image` (an `<img>` runs no script), text/plain otherwise. A PDF is the one
  unsandboxed frame, because Chromium's viewer refuses a sandbox CSP; it gets
  `frame-ancestors 'self'` and `X-Frame-Options: SAMEORIGIN` in place of the
  global DENY (`part-pdf`, only on `/part` with a parsed `application/pdf`),
  and nothing else is frameable. Not on the phone: there a PDF is an
  attachment under `part-sandbox` whatever the request's shape, and its link
  has no viewer (`partInline` and `partView` decide both, so the page and
  `/part` agree).
- Security headers come only from the policy classes (`policy.go`: `app`,
  `compose`, `data`, `part-sandbox`, `part-pdf`, `static-svg`,
  `phone-pair`, `phone-app`, `phone-compose`, `phone-worker`; `phone-app`
  and `phone-compose` are what `app` and `compose` become on the phone
  listener, their `worker-src` the one worker script's absolute URL,
  built from the guard's host; `phone-worker` is `default-src 'none'`,
  that script's alone), applied at
  the final header write (1xx writes are swallowed) and named in
  `Pneu-Policy` (and the process in `Pneu-Instance`, pneu update's
  readiness check); SVG is never `data`; a handler picks one with `usePolicy`
  or gets `app` for HTML and `data` otherwise. Never set a security header
  (`Clear-Site-Data` included: only `Auth.ArmClearSite` does, and on the
  phone listener `PhoneGuard.TakeClearSite`, both through the writer) in a
  handler. Routes come only from the table (`routes.go` `Routes`): a
  new route is an entry with its classes and their media types, its
  disposition, Sec-Fetch-Dest, redirect and cache rules, or it doesn't
  exist. `Checker.Check` is the contract; every response in the web tests
  goes through it and through `Checker.Admit`, which the client proxy runs
  on every upstream answer. A route's `Wait` is the client's
  response-header timeout on it (10s unless the handler is slow on
  purpose, as `/send` is).
- Mutations are POST with Host and Origin checks. localhost is not a boundary:
  the default browser is also the daily browser, so every open tab can reach
  this port. A GET isn't safe for being a GET either: a strict cookie rides a
  cross-site redirect, so a mail's remote image that answers 302 here would
  reach any route as the user. `Auth` (the server's and the client daemon's)
  refuses every `same-site` request (another port of `pneu.localhost` gets
  the cookie and isn't ours) and every `cross-site` one but a GET or HEAD
  top-level document navigation (cookieless, so it reaches only `/open`
  with a nonce), before the `/open` shortcut and the cookie, with a fixed
  403; no `Sec-Fetch-Site` is judged as before (`fromElsewhere`,
  `TestCrossSiteRefused`, hostile case 67). Mail can't link to the app
  either: mailframe.js drops the href of any link whose parsed origin is
  the app's (`appLink`, case 71).
- A write that changes what a list or thread shows bumps the view
  generation once it has written anything (`viewChanged`, view.go; SPEC.md
  "Other windows"), naming the threads it wrote as the database says, not
  as the page does. `X-Pneu-Window` (`from`) is a hint for skipping one
  page's own refresh; nothing may authorize or trust anything on it.
  `/events` subscribes and snapshots `hello` under the locks that order
  `view`, `account` and `status`: keep new state events behind the same
  locks. A client daemon does the same for its pages under its one mutex.
- Nothing writes to an account whose first pull hasn't completed
  (`Server.readOnly`): no tags, undo, mark-read or send. Its closing lastmod
  would swallow the write, and a resumed pull's label refresh would revert it.

- Agent callouts (`internal/callout`): `pneu agent` asks the daemon for
  its `situation` and hands `omarchy-agent-prompt` one fixed template per
  situation, as one argv element. The only values in it are local: the
  situation code, this binary's revision, the config's SSH target, the
  server's revision only as 40 hex (else "unknown"), and on a server its
  own account names (a client's prompt only counts the failing accounts:
  their names are the server's). Never a
  server's error text, its name for itself, or anything SSH printed; the
  prompt says what it reads from the server is data. Golden prompts in
  `internal/callout/testdata` (`go test ./internal/callout -update`, then
  read the diff).
- Versions (`internal/update`, docs/client.md "As built: step 7"): two
  builds are the same only at one revision with neither modified; which is
  older is only `git merge-base --is-ancestor` in this machine's recorded
  checkout after a fetch, run by `pneu update` (never by the daemon, never
  from a timestamp: `vcs.time` and commit dates are never read), cached
  per revision pair in `skew.json` for the daemon to read. Anything
  undecided is `different`. `status.json`'s `server.update` and the page's
  `link.update` carry only the enum and 40-hex-or-`unknown` revisions.
  `pneu update` takes code only from the recorded remote (refusing one
  whose URL changed), fast-forward only, builds beside the live binary
  before touching anything, records `update.json` before deploying, and
  rolls back binary, checkout (only if still clean at the new revision)
  and service as one transaction; readiness is the control socket's
  `status` at the new revision with a new instance plus Auth's cookieless
  403 on loopback carrying `Pneu-Policy` and the same `Pneu-Instance`
  (U5: every policy-writer answer names its process; `status` says
  `listening` only once HTTP is bound). Before the yes only git runs, on
  the recorded checkout, and every read-only git call is
  `--no-lazy-fetch` with `GIT_NO_LAZY_FETCH=1` (a partial clone must
  never fetch a revision the server named); the live binary's build is
  `debug/buildinfo`, never a Go subprocess. Every child inherits the
  update lock (fd 3) so a killed updater's build still holds it; the
  staged build is `.pneu.new.<tx>`, fsynced, re-hashed before the rename;
  directory syncs and the record's removal are checked; the target is
  always held to full readiness (a legacy-style answer is only accepted
  for the old build in a rollback, when update.json's `oldLegacy` says
  so); an unreadable baseline is never "no baseline"; branch and HEAD are
  read again (one snapshot) at every exit that speaks of the checkout,
  shortcuts and `--check` included, never assumed; mutating git runs
  with hooks, auto gc, auto maintenance and fsmonitor off; the network
  fetch and read-only git don't inherit the lock (a credential daemon
  would keep it); `update.json` and
  `skew.json` are parsed by token (docs/client.md "As built: step 7,
  review fixes"). Tests: temp repos, real Go builds of a stub module
  through a wrapper, a fake systemctl, a control socket and HTTP
  listener playing the daemon; never the real ones.

## Environment

- go 1.27, notmuch 0.40 and lieer 1.6 are installed. Per-account notmuch configs
  live in `~/.config/pneu/<account>/notmuch-config`; INSTALL.md is the
  operator doc. Tests never touch those: `internal/testmail` builds fixtures in
  a temp dir from `testdata/`. Tests that need lieer's behaviour run
  `internal/testmail/cmd/stubgmi`, a lieer simulator (its output format, files,
  and token/stall/kill failures); `testdata/fakegmi` is the internal/gmi
  tests' contract fake. `scripts/rehearse` runs INSTALL.md itself in a
  sandbox (docs/rehearsal.md): its numbered steps, the server's install;
  unnumbered sections (Instant mail, Let other machines in, the Client
  path) aren't rehearsed, but Uninstall is: a command there must succeed
  on an install without them. Keep it passing when INSTALL.md changes.
  `scripts/screenshot` captures the app on the fixture mail for the README
  and marketing (docs/screenshots.md); never screenshot a real inbox.
  `scripts/phoneshot` does the same for the phone's pages, at phone sizes
  with touch and iOS's insets, behind `TestPhonePreview` (a stand-in
  guard on a random loopback port, never the real listener).
  `scripts/ctaeval <account> [N]` is the one tool that reads real mail on
  purpose: it runs o's button heuristic over the account's recent HTML
  bodies read-only, in Chromium with all network blocked, bodies handed over
  the DevTools pipe (never HTTP), and never prints message content beyond
  link labels and hosts, nor an error's own words (docs/actions.md,
  "Evaluating it"). Keep it that way; test it on the fixture only.
- The Arch notmuch is built with `retry_lock`, so a contended `notmuch tag`
  blocks rather than failing; `Tag()` bounds the wait with a deadline and
  returns `ErrLocked`. A long `gmi pull` stalls triage on that account for the
  deadline, by design.
- `notmuch show --format=raw --part=N` returns transfer-decoded bytes, but text
  parts keep their original charset; use the JSON's inline UTF-8 content for
  text and raw only for binary parts (`Part()` already does).
- A srcdoc iframe inherits the app page's CSP on top of its own meta CSP, and a
  load must pass both. The app page's policy (`web.AppCSP`, the `app` and
  `compose` classes) is therefore exactly `script-src 'self'; object-src
  'none'; base-uri 'none'; worker-src 'none'`: a second script wall that
  names nothing the frame needs, and no service worker on the desk or the
  link (one would outlive the page and any fix). Never add `default-src`,
  `img-src`, `style-src` or `font-src` to it. The phone's twins differ
  only in naming the phone's one worker in `worker-src` (below).
- `/open?nonce=N` takes a single-use nonce from `~/.local/state/pneu/launch`,
  written by the server at startup and rotated on every successful open. The
  install token stays in the token file and the cookie; never log or print it.
  `pneu open` reads the nonce only after the server answers HTTP, which starts
  after the nonce is written, so it never reads a previous run's file.
- The control socket, `$XDG_RUNTIME_DIR/pneu/control` (`internal/control`,
  docs/client.md), is the only way a process outside the browser talks to
  the server, and no page can reach it: one command line per connection
  from a fixed set (`launch`, `status` (build, instance, `listening` once
  loopback HTTP is up), `reset-window` (arms
  `Clear-Site-Data: "cache", "storage"` for the next authenticated
  same-origin top-level navigation, once, either mode), `unlink` (a client's daemon only:
  it drops the link and acks once its connections are closed; `pneu client
  unpair` sends it before deleting anything), `situation` (the daemon's
  view for `pneu agent`: mode, a client's link reason code, the server's
  revision as 40 hex, failing account names, the skew state; JSON on one
  line, parsed by token: each key once, nothing after, every field
  bounded), `update-checked` (a client's daemon only: reread skew.json),
  `peers-reload <gen> <hash>`
  (a client's daemon refuses it), `phones-reload <gen> <hash>`,
  `phone-confirm <name> <six digits>`, `phone-state`, `phone-reset
  <name>`, `phone-notify-pending <name>`, `phone-notify-confirm <name>
  <version> <six digits>` and
  `phone-notify-test <name>` (the phone listener, below; a client's
  daemon refuses them all,
  a server without one answers `phones off`), `push-reload <gen> <hash>` and
  `push-state <account>` (push sync, below; a client's daemon answers
  push off), whose only arguments are a decimal generation and 64 hex
  digits, or an account name, validated before any handler runs), both ends checking `SO_PEERCRED`
  for our uid, the directory 0700 and ours (`Lstat`, no symlink) or the
  server runs without it. `/open` starts no sync. A throwaway server
  (screenshots, the fixture server) sets its own `XDG_RUNTIME_DIR`, or a
  real `pneu open` could launch it.
- The peer listener (`internal/peer`, docs/client.md "The link"; only with
  `"peer": {"port": N}` in the config, and only with the control socket up)
  binds this node's own tailnet addresses from tailscaled's LocalAPI
  (`internal/tailscale`: the fixed root-owned socket, never a path from the
  environment, 2s per call), reconciled every 10s, never a wildcard. TLS
  1.3, HTTP/2 only, `RequireAnyClientCert`, no session tickets; the pin (SPKI
  SHA-256 in the live generation of `peers.json`) and the whois predicate are
  checked in `VerifyConnection`, and a connection is registered only after
  its full handshake (Go checks the client's CertificateVerify after
  VerifyConnection), under the lock a reload takes. Each connection holds a
  60s whois lease, renewed by a 10s sweep whatever it carries, and is closed
  with all its streams when the lease lapses or whois refuses. A lease
  runs on two clocks (`peer.Clock`, lease.go): the wall clock, which a
  suspend can't stretch, and the awake monotonic one, which a backward
  step can't; it has lapsed when either says so, and its time left is
  the smaller, at registration, `Identify`, the sweep and the timer. A
  lease runs from a reading taken before the whois that grants it,
  admission's or a renewal's; a renewal answered after the old lease ran
  out closes, never extends; the sweep closes a lapsed connection under
  its lock, asking whois nothing, and a renewal rechecks its lease under
  the lock as it takes its reading. A wake (`Woke`) closes every
  connection, and a handshake whose whois came before it doesn't
  register. Every request
  goes through `web.PeerHandler`: the peer is looked up afresh
  (`Identify`), Host must be a listener address, there's no cookie, Origin
  or nonce, `Page.Origin` is the peer record's (`Server.origin`, never a
  header), and every answer carries `Pneu-Protocol`. Routes come from the
  table: `Local` ones aren't served there unless `Upstream` (`/events`);
  `PeerOnly` (`/peer/hello`) exists only there. Logs name peers and nodes,
  never certificates or pins.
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
  `web.PhoneHandler`: Host exactly `<name>:<port>`, `Sec-Fetch-Site`
  `same-origin`, or `none` only on a GET or HEAD top-level navigation
  (`phoneSite`; same-site and cross-site never, navigations included),
  Origin exactly the listener's on anything but
  GET and HEAD, `Identify`, then the `__Host-pneu-phone` cookie (Secure,
  HttpOnly, SameSite=Strict, its SHA-256 the record's, constant time) on
  every route but the `Pairing` ones; a navigation without it gets the
  pairing form or the one-tap page, never a redirect. The Home Screen
  icon (`/phone/icon.png`, the route's `Icon` flag; docs/phone.md "As
  built: the Home Screen icon") is the one route served without
  `Sec-Fetch-Site` or on a `none` that isn't a page: iOS reads it itself
  when the page is added and keeps it for good, so the pages link it by
  the file's hash; never give another route that. A route is on the
  phone only by its own `Phone` or `PhoneOnly` flag, each one a choice
  docs/phone.md "As built: step 3b" names with its reason
  (`TestListenerRoutes` pins the three listeners' sets by name; never
  `/open`, the reauth routes or `/theme.css`; compose and `/send` wait on
  the phone's send being designed). The phone's page (`Page.Phone`,
  `data-phone`) links no desk theme, ignores SSE `theme`, shows a reauth
  as `pneu account auth` at the server, and loads `resume.js`, which owns
  its one stream: on a load, a back-forward restore or a return from
  hidden it closes any stream, opens one, and refreshes or syncs nothing
  before that stream's hello, and a refresh armed while it was hidden
  waits for that hello too. Its controls are touch, not keys (`touch.js`,
  the bar, the views and search sheets, a held row's sheet, the thread's
  strip; docs/phone.md "As built: step 3c"): every phone-only rule is
  under `{{if .Phone}}` and `body[data-phone]`, and each control calls
  the function its key calls, so it sends what the key sends. The desk's
  pages don't change with them (`TestHarnessThreadPage` pins both). A
  phone toast's Undo takes back its own entry by id, never the newest;
  a list, its sheets and the chooser aren't drawn again, nor the page
  reloaded, under a finger (`touchHolds`, `phoneReload`: a new reload on
  the phone goes through it); Tab is the browser's; Back steps through history only on this entry's
  `history.state.fromList`; and every remembered list URL made a link
  or fetched passes `tri.listURL`.
  `/events` there renews the listener's
  write timeout (`Hub.WriteWait`, `web.PhoneWriteWait`) before each
  write, so only a stalled write ends it. On the phone `/tag` refuses
  `thread=` and an undo without its id (the page sends the ids it
  rendered, one action one request, and past 500 sends nothing and says
  so: no batching), a `none` navigation reaches only a page, HEAD only a
  page, a static file or a part, and `/sync` and a first pull's Retry
  take an account at most once per `PhoneSyncGap`, their answers saying
  what was queued and, with nothing, the seconds until it may be
  (docs/phone.md "As built: step 3b", review fixes). The phone's writer maps a phone
  route's `app` and `compose` to `phone-app` and `phone-compose` and answers only those,
  `phone-pair`, `data`, `part-sandbox` and `static-svg`; `part-pdf` and any
  other class a fixed 500. `Checker` with `Phone` holds the phone's answers
  to the same mapping. Pairing's counts
  (`phone/pairing`, the daemon's own file) are written as reserved before
  a try is judged and its outcome before it is answered (an open try or
  a pairing without counts at start is over); codes, numbers, attempts and tokens are never logged or
  stored but as hashes, and only the token's hash crosses the control
  socket. `phones.json` has push state's file discipline (dir 0700,
  files 0600, `O_NOFOLLOW`, parsed by token, generation and hash,
  `phones.lock` never replaced). Tests use `tailscaletest` (a fake
  LocalAPI and a CA), never the real tailscaled. `pneu phone reset` arms
  `Clear-Site-Data` (cache, storage) for the next visit, in memory only;
  it is not a sign-out (`remove` is).
  The phone origin has exactly one service worker (docs/phone.md "The
  service worker" and "As built: step 5a"): `/phone/push/worker.js`, the
  one route with the `Worker` flag, scope `/phone/push/`, class
  `phone-worker`, never `Service-Worker-Allowed`. `WorkerGate`, first in
  every listener's outer handler (ahead of the host check, `/open`, the
  phone's gate page and the mux's redirects), answers 404 to a request
  carrying `Service-Worker` unless it is the phone listener's GET of
  exactly that path as sent (no query, not even `?`) with one
  `Service-Worker: script`; `routed()` refuses it on every other route
  and the worker's route without it; `Checker` holds every answer to it
  by the gate's own rule. The script has no fetch handler and
  touches no network or storage (`TestPhoneWorkerScript` reads it);
  a click opens only `/` or an exact thread path on its own origin. The
  desk's page unregisters every registration; the phone's
  (`notify.js`) unregisters every one but that script at that scope in
  every populated slot, each awaited (`link.unregisterAll`), and says
  what happened: removed only on a true answer. A subscription comes in only through `ParseSubscription`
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
  carries none of them). The corpus checks the worker in both engines in
  a real-time load of its own (`harness.html?only=workers`).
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
- The client daemon (`internal/client`, `internal/link`; docs/client.md "As
  built: step 5a") serves pneu.localhost behind the same `Auth`, answers
  `/open`, `/theme.css` and `/events` itself, and proxies only routes in
  the table (`web.ClientRoutes`; anything else is a local 404, and a
  `Service-Worker` request a 404). Up go no cookie, Origin, Referer,
  Authorization, forwarding or hop-by-hop headers, and no validators on
  `/static/`. Down comes only what `Admit` rebuilds after Check (one
  Content-Type, Content-Length, part ranges, a rebuilt disposition, a
  checked Location), installed on the policy writer at the first final
  status: 1xx swallowed, trailers dropped, never Set-Cookie, ETag or the
  server's cache or security headers. No body ever goes out without a
  Content-Type (net/http would sniff one, nosniff or not): only 204, 304
  and 301/302/303/307/308 may be untyped, and they carry no body, on both
  the server's writer and the proxy's. A local failure says `Pneu-Link:
  not-sent` only when no connection was ever handed to the request
  (GotConn), else `unknown`; a compose form's own POST `/send` gets the
  client's send page instead (compose class, never reloads itself). The link dials only the address its own
  tailscaled gives for the pinned StableID after a whois passes, over one
  transport per up period whose connections all close when it goes down or
  its 60s whois lease lapses; `link.PinnedTLS` is the only place
  `InsecureSkipVerify` may appear. Its state is a local reason code, never
  server text. Credentials: `peer/client.pem` and `peer/pin.json` in the
  state dir (0700 dir, 0600 files, checked on every load), never
  config.json. The client daemon holds an flock on `peer/daemon.lock`
  (never replaced) for its life and won't run without it or without its
  control socket, both taken before it loads credentials; `pneu client
  unpair` sends `unlink` and, with no daemon answering, deletes only under
  that lock. `peer/pair.lock` makes pair (read, then write), unpair (read,
  ask, then delete) and a daemon's start (lock, then load credentials) one
  transaction each, so none interleaves with another. A tracked
  connection's close and its removal are one `once.Do`. A session's close waits for dials
  in flight as well as closing its connections. `Link.Unpair` returns only once every session the link owns
  (pending, live, going down) has finished closing. Pairing runs one fixed `ssh -T -o … -- <target>
  'PATH="$HOME/.local/bin:$PATH" exec pneu peer add --stdin'` (a
  non-interactive SSH session may not have ~/.local/bin on PATH; exit 127
  says so), the request on stdin and the answer parsed strictly
  (`peer.ParseAddResult`).
  Its live side (docs/client.md "As built: step 5b"): exactly one upstream
  `/events`, whose first event must be `hello` and after which only
  `syncing`, `sync`, `account`, `auth`, `status` and `view` pass, each
  ≤ 64 KiB, decoded into its `web` type, held to shape (accounts in the
  link hello's set, enums, plain bounded text, a view's gen above the
  last) and re-encoded; never raw bytes, never `link`/`theme`/`hello`
  from upstream; every byte and block charged to a token-bucket budget
  (`client.Budget`) before parsing, over it the stream closes and backs
  off, reset only after 60s healthy. 60s of silence calls down the
  session that carried the stream (`Link.Stalled(id)`), never a later
  one. Account names are `config.ValidName` everywhere, exactly
  `^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`: refused (never cleaned) at the
  server's config, `pneu account add`, the link's hello and the handshake;
  a suggested command shows `<account>` for anything else.
  Sleep (`internal/wake`, docs/client.md "Waking from sleep"): every Go
  timer stops in suspend, so the link, the client's status.json and a
  server's status.json, sync, peer listener and phone listener watch for
  a wall-clock jump instead (a server's wake closes its clients'
  connections, which redial as after any drop);
  on one the session goes and the link says `starting`, and stays so
  through transient failures for `link.Waking` (the page shows a
  welcome-back progress page off `State.Asleep`). A request that
  finds the link `starting` waits up to `SettleWait` for it; a safe one
  (GET/HEAD, no body) that dies on a live session is retried once on a
  fresh one (`Link.Reconnect`), a mutation never; a failed page
  navigation always gets the error page.
  Pages get the daemon's own `hello` (state as last known, plus `link`),
  `link` on every change, its own desk's `theme`. The server's name shown
  anywhere is the SSH target, never hello's. status.json there is version
  2 (`client.StatusV2`: this daemon's `updated`/`running`, the last valid
  status's counts within limits, `server` in local codes), at most one
  write a second. A page navigation while the link isn't up is the
  binary's own error page (`/client/static/`); `/client/link` (read) and
  `/client/retry` (no input) are the only other `/client/` routes, all
  `ClientOnly` entries in the route table.
- Server work from a client (`internal/remote`, `cmd/pneu/accountremote.go`,
  `relay.go`, `accountstdin.go`; docs/client.md "As built: step 8" and its
  Y1–Y3): `pneu account add|auth|status` on a client runs `ssh -T
  <config.SafeSSHOptions> -- <target> 'PATH="$HOME/.local/bin:$PATH" exec
  pneu account <verb> --stdin'`, the command a fixed string per
  `remote.Verb` (never built from input), the parameters one JSON object
  as stdin's first line (16 KiB; exact keys, each once, strings and
  booleans, all required; `remote.Parse*`). The server answers with
  line-delimited events (`progress`, `waiting`, `consent-url`, `result`,
  `error`; ≤ 8 KiB a line, exact keys per kind, text plain at 500 runes, a
  closing `result`/`error` and nothing after; `remote.ParseEvent`); its
  stderr reaches the terminal only as plain prefixed lines. **No pneu ssh
  ever forwards anything**: every one, consent included, has
  `ClearAllForwardings=yes` (a real-ssh `-G` test holds it against a
  config adding forwards, `Match command` included); never add `-L`, `-R`,
  `-D` or `ClearAllForwardings=no`. auth's consent comes back through the
  relay: the client binds 127.0.0.1:8080 and [::1]:8080 itself, takes one
  `GET /` whose query is Google's callback keys only with this consent's
  state (`remote.ParseCallback`), answers fixed text (never reflecting the
  request), and sends `{"callback":…}` as one more stdin line; the server
  replays it to lieer on 127.0.0.1:8080. The consent URL is opened only if
  `gmi.ValidConsentURL` passes, the one rule every consent URL meets. The
  remote command's context (heartbeat, stdin's end, signals) covers the
  lock wait and every gmi it runs; each gmi pneu account runs outside a
  terminal is a process group of its own (`procgroup.go`): SIGINT, grace,
  SIGKILL to the group, and the lock is released only once the group is
  gone. Consent is bounded at 10 minutes and the token check at 2; on the
  client, a closing event closes the relay and stdin at once (ssh killed
  5s later if it lingers), and the relay has a 3-minute bound for the
  consent URL and 10 minutes from it, with time, size and connection
  limits on its listener. `pneu gmi` on a
  client refuses. Every ssh command pneu prints is `config.SSHHint` (the
  same safe options), or a local `pneu account …` where that exists. Fix
  with agent has a `reauth` situation (`control.Situation.Reauth`, a
  count), and a client's page shows `pneu account auth <name>` instead of
  Reconnect (the server answers that 409 `reauth-on-server`).
- `peers.json` (`$XDG_STATE_HOME/pneu`, 0600, O_NOFOLLOW, a generation and
  a hash over its content) is written only by `pneu peer add|remove` under
  an flock on `peers.lock`, a file never replaced (N8), with temp + fsync +
  rename + fsync dir. They hold the lock until the daemon acknowledges
  (`control.ReloadPeers`, 5s) naming generation and hash; a removal is
  acknowledged only once that peer's connections are closed and their
  handlers returned, including connections that closed before it (a
  connection leaves the registry only when finished). No daemon: "applies at next start". No ack: "pending",
  never "done". The server's key pair is `peer/server.pem` (dir exactly
  0700, file 0600, both checked on every load).
- Push sync (`internal/google`, `internal/push`, `cmd/pneu/push.go`;
  docs/push.md, its "As built" sections): server only, optional per
  account; the 30s poll is untouched and push only adds syncs. A Gmail
  watch per mailbox (`INBOX` changes only) posts to topic `pneu-<account>` in the user's **push
  project**, a GCP project of its own (never lieer's) with its own
  Desktop client; the daemon keeps two `:pull`s outstanding on
  subscription `pneu-<account>` with the owner's token (`pubsub`,
  `openid email`; `sub` pinned at init), and each mailbox's token is only
  `gmail.metadata` (getProfile, watch, stop). A message is only a nudge:
  `Engine.Nudge(account)` then ack; its body is never decoded, so a
  forged one can only cause a sync. One server per push project
  (subscriptions carry a `pneu-install` label; another's is refused).
- Push state is `$XDG_STATE_HOME/pneu/push/` (dir exactly 0700, `Lstat`;
  files 0600, `O_NOFOLLOW`, size-capped, parsed by token): `state.json`
  (generation, project, install, client, owner, accounts `on` |
  `off-pending`, refresh tokens) and `client.json`, written only by the
  CLI under `push.lock` (never replaced; temp + fsync + rename + fsync
  dir, generation+1, SHA-256 of the bytes), never config.json. The daemon
  only reads them, holds `daemon.lock` for life, and applies a generation
  on `push-reload <gen> <hash>` (`ok` | `stale` | `mismatch`; workers
  cancelled and joined before `ok`, no network in the handler);
  `push-state` reports instance, generation and health. The CLI decides
  "no daemon" only by taking `daemon.lock`; no ack is "pending", never
  "done". Consent and network calls run outside `push.lock`, and every
  commit re-reads under it and refuses what changed meanwhile; the one
  exception is `--off`: off-pending, ack, refresh and `users.stop`,
  removal, holding the lock throughout, since released around the stop
  a concurrent `account push` could start a watch the stop then ends
  (`users.stop` ends every watch on the mailbox). Topic, subscription
  and grants stay.
- The Google boundary is `internal/google` alone: one `http.Client`,
  three constant hosts (`oauth2`, `gmail`, `pubsub.googleapis.com`; tests
  swap a base through an unexported hook, never config or env), no
  redirects, no environment proxy, bodies capped at 64 KiB into fixed
  structs, every token answer's scope set checked exactly. Failures are
  `*google.Error{Op, Code}` in a closed vocabulary; nothing Google wrote
  reaches a log, a terminal, a remote event, a page or status.json.
  `cmd/pneu/pushwords.go` is the only place a failure becomes words, and
  the daemon logs only op and code. Push's health (`push:` in the account
  view and status.json, closed enums) never feeds `sick`.
- Push consent: pneu builds the URL (PKCE, state, the owner's nonce),
  which must pass `gmi.ValidConsentURL`. On the server it binds
  127.0.0.1:8080 and [::1]:8080 (Go's default bind: a TIME_WAIT passes,
  a listener never does) and holds them until the callback; from a client the relay forwards the callback
  line and the server checks `state` against its own consent in constant
  time and exchanges only the code (remote verbs `push`, `push-off`,
  `push-init`; the push client JSON travels as its three fields). A
  working stored grant is reused unless `--reconsent`. An owner consent
  must be the pinned `sub` (a new owner only with `push init
  --replace`, every account off); a mailbox consent must be the
  configured address by `getProfile`, and no two accounts one address. pneu never revokes a grant;
  it points to the permissions page with the owner caveat (an owner that
  is also a pushed mailbox loses both grants to one revocation).
  Tests use `internal/google/googletest` (a fake of every call, failure
  injection, a fake clock), never real Google.
- The Web Push boundary is `internal/webpush` alone (docs/phone.md "As
  built: step 4"; nothing wires it in yet): nothing else POSTs to a push
  service. A subscription comes from a page, so only `ParseSubscription`
  makes one, refused never cleaned: exactly `https://`, a host on the
  constant list (`web.push.apple.com`), a path of unreserved characters,
  no userinfo, port, query, fragment or percent-encoding, 2,048 bytes;
  `p256dh` a P-256 point, `auth` 16 bytes, canonical unpadded base64url.
  The request is built from the host constant and that path. The dialer
  refuses the whole dial if any resolved address isn't public (loopback,
  private, link-local, multicast, the tailnet's `100.64.0.0/10`, special-
  purpose blocks, IPv6 outside `2000::/3` and the prefixes that embed
  IPv4), connects only to the addresses it checked, on 443, and its
  `Control` checks again. No config, environment or hook adds a host or
  moves an address; tests reach `internal/webpush/webpushtest` only
  through `internal/webpush/internal/testhook` (resolver, the connect
  after the check, TLS roots, the elapsed-time clock), never a real push
  service. Each `Send` owns its connection: it dials and runs the TLS
  handshake itself inside its deadline, sets that deadline on the
  socket, hands the connection to a transport made for that one request
  (`DialTLSContext` yields it once; no other dial), and closes the
  socket, without close_notify, before the answer's body and whatever
  happened. Never let a transport dial for a send: Go detaches its dial
  from the request's cancellation and pools what it gets. The
  connection reads nothing before the first write (HTTP/1 logs, quoted,
  bytes that arrive before it counts a request) and ignores the
  transport's deadline calls. The handshake offers h2 only when the
  transport has HTTP/2 (not under `GODEBUG=http2client=0`). A 201
  counts only once the body is all out within the deadline (HTTP/2:
  `WroteRequest` without an error, which Go fires after the DATA
  flush; HTTP/1: the connection's writes ending in the body, because
  its `WroteRequest` comes before the last flush), else `network`. The
  timeout and the TTL budget start at `Send`'s entry. The transport's
  `RoundTrip` is called directly (never an `http.Client`, which parses
  and may follow `Location`): no redirects, no environment proxy, 10s to
  the status, the body never read, only 201 accepted. One `Send` puts
  the body on the wire at most once: `GetBody` refuses once
  `httptrace.WroteHeaders` has fired, and there is no second connection,
  so Go never replays the POST. Failures are `*webpush.Error{Op, Code,
  After}`, a closed vocabulary and a `Retry-After` (every digit read,
  saturating) clamped to what is left of the message's TTL on the
  monotonic clock; nothing a push service wrote reaches a log, a page or
  status.json.
  `GODEBUG=http2debug` makes Go's HTTP/2 client print `:path` and
  `authorization`, the one known way a capability reaches a log: an
  operator's own act, never on a server with phones. `Send` sends once:
  retries, and the 401/403 retry, are the caller's. Every body is one
  size (`BodySize`); a payload over `MaxPayload` is refused, not cut.
  VAPID: `phone/vapid.pem` (the peer key's rules: dir exactly 0700, file
  0600, opened `O_NOFOLLOW|O_NONBLOCK` and checked regular before a read,
  4 KiB, one PKCS #8 P-256 block whose DER is exactly what `MarshalPEM`
  writes), written once by link and never replaced; stale `.vapid-`
  temp files are removed at every load, by names read from the checked
  directory and matched literally (never a glob, which reads the
  directory's own name as a pattern), regular files of ours alone,
  cleanup and creation under an flock on `phone/vapid.lock` (never
  replaced). The directory is opened once as an `os.Root` (the
  directory `Lstat` saw, 0700, ours) and the whole transaction is
  relative to it, so swapping the path changes nothing; each named file
  is `Lstat`ed before and after its open (a Root follows an in-root
  symlink). Tokens: ES256 as raw `R || S`, `aud` the endpoint's origin,
  `exp` 12 hours (at most 24), `sub` the configured contact (https with
  a host name, or `mailto:` one address judged as its escapes decode: no
  control, space or non-ASCII byte), and the body's key id never the
  VAPID key; the zero `Key` gives empty strings and errors, never a
  panic. `Topic` is opaque (an HMAC under a key derived from the VAPID
  key). The VAPID key, a subscription's keys and its endpoint (a
  capability) are never logged, printed or put in an error: `Key` and
  `Subscription` implement `fmt.Formatter` on the value and keep their
  parts behind an unexported pointer to a pointer (held in another
  type's unexported field, fmt prints them by reflection, and under `%s`
  it prints a pointer to a struct as the struct), so every verb and
  `encoding/json` see nothing; the fake's types redact for every verb
  and JSON. RFC 8291's example is pinned byte for byte
  (`TestRFC8291Example`), and the fake's own checks are tested against
  hand-built requests.
- The model boundary is `internal/attention/model` alone (docs/attention.md
  "As built: step 2"): nothing else starts a classifier, and pneu opens
  no connection for it. `claude` runs the CLI `FindClaude` resolved once
  at startup (absolute, symlinks resolved, never under an
  `agent-accounts` dispatcher directory) with the fixed argv
  (`claudeArgs`: `-p --safe-mode --setting-sources "" --tools ""
  --strict-mcp-config --mcp-config '{"mcpServers":{}}'
  --system-prompt-file <file>`, the `Schema` constant, `--output-format
  stream-json --verbose --model haiku --no-session-persistence`, pinned
  literally in `TestClaudeChild`; move `PromptVersion` with the prompt
  or schema). The prompt (`SystemPrompt`, and the owner's notes, when
  there are any, as `notesSection`'s marked section) goes only in that
  file, 0600 in the run's own 0700 directory beside the working
  directory: never in the argv, which /proc shows every user;
  `exec` runs the configured absolute path, resolved once. Both files
  pass `model/trust.go`: regular, owned by root or our uid and not group-
  or world-writable, the directory likewise, a claude script only in a
  root-owned directory; re-`Lstat`ed before every run, checked again on
  any change, `untrusted` (off until restart) if it fails. That guards
  against an accidental wrapper or a file others can write, not against
  an attacker running as the user. Every child gets an environment built
  from scratch (`model.Env`: `HOME` and `USER` from the user database
  only, never inherited; `PATH=/usr/local/bin:/usr/bin`, `LANG=C.UTF-8`;
  never `CLAUDE_CONFIG_DIR`, `ANTHROPIC_*`, a provider switch, a proxy or
  anything inherited), an empty temp working directory, its own process group
  SIGKILLed and waited for on every exit, 60 seconds, stdout and stderr
  bounded. With any model configured the daemon sets its own
  `RLIMIT_CORE` to 0, soft and hard, at startup (`model.NoCoreDumps`), so
  every child inherits it, gmi and notmuch included; never raise it, and
  know a piped `core_pattern` honours it only if its helper reads `%c`
  (systemd-coredump does). Every claude run's envelope is checked a line
  at a time: one init, first, tools exactly `StructuredOutput`, no MCP
  server, `apiKeySource` `none`; one result, last, a success, input
  tokens at most 2,500 plus the bytes sent and the notes; the answer parsed by token,
  attention never `now`. An isolation failure any line shows wins over
  any other failure of the run and turns that account's model off until
  restart. The envelope proves no tools, no MCP, no API key and input
  within the allowance; it can't prove nothing else reached the model
  (short extra instructions fit in the allowance). The message goes as
  one JSON object (`Input.Encode`), never text spliced into a prompt,
  its body `notmuch.PlainPart` (never an attachment or anything under
  one), and only while it is in the inbox with the files its verdict was
  judged from, checked again before the answer commits. Besides the
  message, only `earlier` leaves the machine: the date and subject of up
  to five other messages from its single From address, dated in the 14
  days before it (`notmuch.Recent`, the query only the address's
  letter-and-digit words as one phrase, each result's From compared
  exactly); never their bodies or anything else. The owner's notes
  (`attention.txt` beside config.json, `model.LoadNotes`: read once at
  startup, regular, ours, not group- or world-writable, `O_NOFOLLOW`,
  4 KiB, UTF-8, no control characters but newline and tab, refused
  never cleaned) go in claude's prompt or exec's `notes`; a refused file
  is a `model.NotesCode` in the account view, never its text, and the
  model runs without them. The effective prompt version
  (`Classifier.Prompt()`: `PromptVersion`, plus 8 hex of the notes'
  SHA-256) keys the ledger and is recorded on each model verdict; a
  change re-judges the inbox's model verdicts from another version, never
  a user's, a rule's or a kept one. Failures are
  `*model.Error{Code}` (`*model.SetupError` at startup, its detail for
  the log alone); nothing a run printed reaches a log, a page or
  status.json, and the account view names backend and state by enum,
  never a path. A call is reserved durably in `attention/<account>.calls`
  before it starts, the daily cap (UTC day) checked at that moment; a
  message goes at most once per effective prompt version while its verdict is
  retained (reservations of evicted verdicts are pruned after 48 hours);
  the answer, kind and attention only, is kept with its reservation, and
  a message due again under a version it was answered under takes it
  with no call. A message whose mail doesn't read from the database for
  its turn waits alone (model `waiting`, `mail`); one that left the
  inbox is dropped.
  Model answers call `OnChange` coalesced, every write included. Tests
  run the test binary as a fake CLI (`model/fake_test.go`, hard-linked,
  never a symlink), never the real one.
- Attention corrections (`internal/web/correct.go`, `web/static/attn.js`;
  docs/attention.md "Correction"): `POST /attention` makes the ids the
  page rendered (only the account's inbox messages exactly among them)
  `user` verdicts. A rule comes only from the user, only through a
  preview's token (`GET /attention/{account}/{msgid}`, single use, two
  minutes; its own slots, taken before any lookup; `POST
  /attention/rule` takes the token and a level, never a sender). Both
  refuse as tag writes do, plus attention off or unhealthy, undo
  through the tag ring (`Engine.Apply`; a failed undo answers `undo`
  `gone` | `later` | `dropped`, and only `later` stays on the ring), and
  write neither notmuch tags nor run gmi. A write that evicted another
  message's verdict (`Inverse.Evicted()`) also sends an unnamed `view`.
- Arrival (`internal/attention/arrival.go`; docs/attention.md "As built:
  arrival"): the cutoff is the process's start (`Options.Now` at `New`),
  and only `Verdict.Arrived` is stored. An arrival is set once, on a
  message's first verdict, from its oldest file's time, which is
  Gmail's `internalDate` (lieer sets it): unread, after the start,
  within 30 minutes before `Options.Now`, and confirmed by notmuch just
  before the commit. Later verdicts carry it; a re-decision may remove
  it, and nothing ever adds one. pneu's own inbox writes are quiet in
  memory: `web.Server.quiet` calls `Engine.Quiet` before any write
  adding `inbox`, and `Quiet` never waits on the store or fails. A
  verdict dropped within the hour of its making goes quiet too.
  Inventing an arrival is the failure to avoid; losing one is accepted.
  The phone's buzz is the one reader (`Verdict.Buzzes`, `OnBuzz`, a
  pass's first verdict only; docs/attention.md "Read by the buzz").
- `~/.local/state/pneu/status.json` (0600, tmp+rename) is the bar widget's
  only input: unread inbox threads, five sender first names, per-account sync
  health, onboarding `state` and first-pull `progress`, `running`, `updated`;
  while some account's inbox is sorted by attention (on and healthy),
  `attention` (unread threads by their unread messages' highest level,
  `now`/`today`/`later`/`never`, per document and per sorted account; an
  unsorted account's unread counts as today) and `nowSenders` (up to five
  first names of threads at `now`), which make the widget's number
  `attention.now` plus `attention.today`, in the accent colour only while
  `now` is above zero (status.js `hot`; the widget takes `attention` only
  whole, four bounded counts adding up to `unread`), and the Later
  station's count `attention.later`. A sorted account's `unread` is its tally's, so the
  four always add up to it; a tally that is late or never holds still
  leaves `attention` and `nowSenders` out, every account's too. The
  tally, like a sorted inbox, is one scan cached per account by notmuch
  `Revision` and that account's verdict generation (`Snapshot.Gen`). The server rewrites it at startup, after every
  sync or push, 500ms after a burst of tag writes, every 5 minutes, and with
  `running:false` on a clean stop; the widget calls it stale at 20 minutes.
  Each rewrite is also SSE `status` (the same doc), and `/events`' hello
  carries the last one: a client's status.json (version 2) is built from it.
  Never put the token, a nonce, or message content in it. The widget
  accepts versions 1 and 2.
- `pneu gmi <account> <args>` takes the account's flock (the engine's lock,
  waiting up to 10 minutes), sets `NOTMUCH_CONFIG`, cds to the lieer dir, and
  execs gmi with the lock fd inherited, so gmi holds the lock for its own life.
- lieer semantics that matter (verified against upstream docs): tags `inbox`,
  `unread`, `flagged`, `trash`, `spam`, `sent`, `draft` map to labels. Archive is
  `-inbox`. Only one of inbox/spam/trash may be set, so trash is `+trash -inbox
  -spam` and spam `+spam -inbox -trash`.
  `gmi send -t` reads RFC822 from stdin. Push refuses, without `-f`, any
  message whose Gmail historyId is above lieer's last pull ("remote has
  changed, will not update"), and the pull that follows overwrites the local
  tags. Pushing a message is such a change, so pneu's debounced push runs
  `gmi sync`, not `gmi push` (`gmi.OpPush`): its pull moves the historyId
  past our own change, and reading then trashing a message still sticks.
  Never `-f`: it would undo real remote changes.
- lieer pushes messages whose notmuch lastmod is above its stored lastmod. A
  full pull (not the usual partial one) ends by storing the database revision
  at its end, so a tag written during that sync is never pushed, and any
  pull sets messages with Gmail history to their remote labels, overwriting
  a write made while it ran. The engine records every tag write
  (`Engine.NoteWrite(account, changes, ids)`, called after each) and after a
  sync or push re-applies the ones made during it, or all it carried if lieer
  refused part of its push, then re-marks them with `+pneu-touch`
  `-pneu-touch` (a no-op re-apply doesn't bump lastmod) and pushes. Only
  pneu's own changes are replayed, never whole tag sets. Each repository
  ignores the tag (`gmi set --ignore-tags-local pneu-touch`, which
  `pneu account add` runs). lieer's refusal lines are logged.
- Onboarding (docs/onboarding.md): `gmi.FileState` reads an account's state
  from lieer's files (credentials are only stat'ed, never read). The engine
  runs the first pull itself (`firstPull`): `--resume` when a resume file
  exists, mail/tmp emptied first (unless lieer's own fcntl `.lock` is held),
  no timeout but a 10-minute watchdog that counts reads (`/proc/<pid>/io`)
  as well as output, SIGINT on shutdown, progress parsed from lieer's non-TTY
  output. Any run whose output says `invalid_grant` wraps `ErrReauth`; only
  then does the app offer Reconnect. Reconnect runs `gmi pull -t` first and
  stops there if the credentials work. Otherwise it runs
  `gmi auth -f -c <client JSON>` with `BROWSER=true` and hands the printed
  consent URL, which must be Google's, to the page. lieer's consent server is
  fixed at localhost:8080 and binds without SO_REUSEADDR, so a connection
  still in TIME_WAIT fails it for a minute; `CheckAuthPort` binds the same
  way. The test suite binds 8080 too: never run it while a real consent
  (an install's step 5, a Reconnect) is waiting. Every gmi run pneu starts
  sets `PYTHONUNBUFFERED=1`: its output is a pipe, and lines pneu acts on
  (the consent URL, progress) must arrive while gmi runs. It also sets
  `PYTHONIOENCODING=utf-8` and `PYTHONUTF8=1` over any inherited values
  (`gmi.PythonEnv`), so the ASCII markers pneu matches read as written.
- `gmi send` prints its "receiving content" bar and then "message sent
  successfully: <gmail id>" only after the Gmail API accepted the message; a
  failure after that is the local copy's, and the message must not be resent
  (`gmi.Result.Accepted`).
- A send is idempotent on its draft id, the form's `message_id`, which
  compose.js keeps with the localStorage draft (a second copy in the
  sessionStorage marker; the submit is blocked if localStorage won't keep
  it). `SendLog` (`$XDG_STATE_HOME/pneu/sends/`, dir 0700, files 0600,
  temp + fsync + rename + fsync dir) holds a reservation for (account, id,
  payload hash) before gmi is handed anything, then the result: accepted,
  accepted-no-local-copy, unknown, or rejected. Only rejected frees the id,
  and only a failure that proves nothing went out is rejected: `ErrBusy`
  (gmi never started) or `gmi.Result.NotSent` (lieer exited on its own
  before its "sending message" line, from a scan of the whole output
  stream, never the tail). After that line, anything short of acceptance
  is unknown, whatever HTTP error follows. A reservation with no result is
  unknown too: "may have been sent", never resent. Same id and hash gets
  the recorded answer; a different hash is refused. The hash is the
  server's, over what it sends. Records are kept 30 days from the last
  submit (`SendKeep`; a replay refreshes it); a submitted draft keeps its
  id until discarded. Mailto unsubscribes use the same log, keyed by
  account, message and mailto. Known limit: httplib2 (lieer's transport)
  resends a POST whose connection dropped, so one `gmi send` can send
  twice; that is lieer's, not patched here.
- Theme contract: `install/pneu-theme` (installed as an Omarchy theme-set.d
  hook) writes only `color-scheme`,
  `--bg`, `--fg`, `--accent`, `--selection` to `~/.config/pneu/theme.css`;
  app.css derives muted/border/unread from bg/fg with `color-mix`. Don't add
  rungs to the hook or hardcode them in app.css.
  The hook also writes the launcher icon, the drawn mark alone in `--accent`
  (hicolor scalable only; launchers scale fixed sizes up on HiDPI and the
  pixel cut shows its blocks), from the copy of mark.svg INSTALL.md puts in
  `~/.local/share/pneu`: the hook runs as a copy and can't read brand/.
- An empty list shows pneu's mark (the `mark` template in base.html, the
  drawn cut of brand/mark.svg) as a faint watermark in the theme's colours.
- HTML bodies render in the app's colors unless the sanitized document
  declares a background or text color (inline style, `<style>`, `bgcolor`/
  `text`/`color`/`background` attributes), in which case the frame is the
  off-white sheet. The themed rule is built only from strictly validated
  `#rrggbb`/`light|dark` values read off our own stylesheet; the hostile
  corpus (cases 41–44) covers the detector.
- The databases are split per account because one shared database would merge
  any message with the same Message-ID (mail between the accounts, CCs to both)
  into one tag set and the two lieers would fight over it. Don't merge them.
