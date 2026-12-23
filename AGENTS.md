# pneu — working notes for agents

Gmail-native mail client for Omarchy. README.md is the pitch, PLAN.md is the design
and build order; this file is the working contract. Read PLAN.md before touching code.

This file holds the rules that apply everywhere. Each area's detail is a file
in `docs/agents/`, part of the same contract: before the first edit in an
area's paths, read its file whole. It is kept out of here only because this
file is loaded into every request of every agent; a rule there binds as one
here does, and a new area rule goes there, not here.

## Areas

| Touching | Read | The rule most often broken |
|---|---|---|
| `internal/phone`, the phone listener's side of `internal/web` (`PhoneHandler`, `notify.go`, `buzz.go`, `shell.go`, `touch.js`, `notify.js`, `resume.js`, the shell's files, the worker scripts, compose's card and `compose.js`'s phone half), `pneu phone`, `scripts/phoneshot` | `docs/agents/phone.md` | Phone markup and CSS stay under `{{if .Phone}}` and `body[data-phone]`; a route is on the phone only by its own flag; never the real tailscaled or a real push service from a test. |
| `internal/webpush`, anything that sends through it | `docs/agents/webpush.md` | Nothing else POSTs to a push service; an endpoint, a subscription's keys and the VAPID key are never logged or printed. |
| `internal/peer`, `internal/client`, `internal/link`, `internal/remote`, `internal/tailscale`, `pneu client`, `pneu peer`, `pneu account` from a client | `docs/agents/client.md` | No pneu ssh ever forwards anything; the proxy passes only table routes, and only what `Admit` rebuilds. |
| `internal/imgproxy`, `internal/imgstore`, `internal/prefetch`, `web/static/trackers.js`, the `/img` routes, mailframe.js's image map (`mapImages`, `cspFor`) | `docs/agents/trackers.md` | Nothing but `internal/imgproxy` fetches a URL a message names, every hop meets its contract before DNS, and a URL or host never reaches a log. |
| `internal/google`, `internal/push`, `internal/contacts`, `pneu push`, `pneu account push`, `pneu account contacts` | `docs/agents/push.md` | Constant Google hosts only; nothing Google wrote reaches a log or status.json, nor a page but a contact's name, address and redrawn photo. |
| `internal/attention` and its `model`, `internal/web/correct.go`, `attn.js` | `docs/agents/attention.md` | Only `internal/attention/model` starts a classifier; inventing an arrival is the failure to avoid. |
| `internal/update`, `internal/callout`, `pneu update`, `pneu agent` | `docs/agents/update.md` | Which build is older is only `git merge-base` in the recorded checkout; a prompt carries only local values. |
| `internal/gmi`, the sync engine, the first pull, Reconnect, `/send` and its outbox, `pneu gmi` | `docs/agents/lieer.md` | Never `gmi -f`; a send that may have gone out is never resent. |
| any `_test.go`, the JS suites, `scripts/test`, `internal/testslot`, `testmem`, `testpark`, `teststand`, `cputest`, `internal/testmail` | `docs/agents/tests.md` | A test waits for the state it means, never for time to pass; a bound is replaced by what it stood for, not by a longer one; a run leaves no process behind; a failure a rerun cures is still a fault to find. |
| `shell/`, `manifest.json`, `install/`, `brand/`, whatever writes status.json | `docs/agents/shell.md` | Nothing from status.json reaches a command; `omarchy plugin validate .` must pass, and it refuses a symlink anywhere in the repo. |

## Shape

- Gmail is the backend. lieer (`gmi`) syncs each account into a maildir, one
  notmuch database per account indexes it, a Go server on 127.0.0.1 renders it at
  `pneu.localhost`, and `pneu open` shows it as an `--app` window of the default
  browser. Mail moves only through `gmi`, and only the server runs `gmi`
  unattended. pneu itself talks to Google only through `internal/google`,
  on a server, for two optional features: push sync (docs/push.md) learns
  *when* to sync, and contacts (docs/contacts.md) reads the address book
  for sender photos and suggestions. Fixed hosts, never mail. The
  server's other reach outward is a message's own remote images, fetched only by `internal/imgproxy`, when its page asks
  or when it arrives (the prefetch pass, docs/trackers.md, step 4).
- One binary: `pneu` (or `pneu serve`) is the server; `pneu open` waits for it,
  sends `launch` over the control socket (a sync on every account), and
  launches or focuses the window through `omarchy-launch-or-focus-webapp`
  (pattern `pneu.localhost__open`, the class minus browser prefix and profile);
  `pneu gmi <account> <args>` is the manual lieer run (docs/agents/lieer.md);
  `pneu account add|auth|status` sets an account up (INSTALL.md step 5),
  and on a client runs on the server over SSH (docs/agents/client.md);
  `pneu push init` and `pneu account push <name> [--reconsent|--off]` set
  up push sync (INSTALL.md "Instant mail"; docs/agents/push.md), the same way;
  `pneu account contacts <name> [--reconsent|--off]` turns contacts on
  or off (INSTALL.md "Sender photos"), the same way;
  `pneu peer add --stdin|list|remove` pairs other machines' clients
  (docs/agents/client.md);
  `pneu phone init|add|list|remove|reset|confirm|test` sets up and pairs
  a phone and confirms and tests its notifications, at the server's
  terminal (a client refuses with the SSH command; docs/agents/phone.md);
  `pneu client pair <ssh-target>|unpair` makes this machine one
  (docs/agents/client.md);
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

- Dependencies: a well-used, maintained library beats code of our own
  wherever the code would implement a spec or read hostile input (crypto
  protocols, auth flows, parsers, encoders): ours has had one reader, a
  library thousands. Write it here only when it is glue, or no library
  meets a requirement, and the code says which requirement. A Go module
  qualifies when it is the stdlib or `golang.org/x`, or else has a known
  maintainer, real use (pkg.go.dev importers), a release in the last year
  or is small and finished (`rsc.io/qr`), no cgo and a small tree of its
  own; and it does no I/O we don't hand it (our `http.Client`, resolver,
  file), so INSTALL.md's audit of what pneu connects to still holds. The
  commit that adds one says why it qualifies and updates INSTALL.md: the
  module count and list (Audit item 1) and, if what pneu connects to
  changes, item 2. Dependabot (`.github/dependabot.yml`) and `govulncheck`
  (`scripts/test --full`) keep them current: Cue lands a bump on Jordan's
  Approve once `scripts/ci` passes on it (`.cue.yml`), and `scripts/ci`
  fails one that brings in a module or a Go that main's go.mod doesn't
  name, for this rule's commit to come first. The stdlib comes first when
  it has the thing (`encoding/json/v2` over a JSON reader of our own).
  Three rules stand for their own reasons, not for being stdlib: no MIME
  library (`notmuch show` is the one parser), no HTML sanitizer on the
  server (DOMPurify in the browser, behind the sandbox), and notmuch and
  gmi through their CLIs.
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
  in Chromium and in WebKit (the phone's engine): `go test -count=1 ./testdata/hostile`
  runs both, WebKit headless in namespaces of its own that reach nothing but
  its loopback (testdata/hostile/README.md), and skips an engine that isn't
  installed. A mail frame has one policy, on the desk and the phone
  listener alike (docs/trackers.md 4d): `img-src` this message's parts,
  this frame's generation of the image cache (`/img/<account>/<gen>/`)
  and `data:`, on the page's own origin (the listener's on the phone,
  `Server.origin`), never a scheme source nor another host; a remote
  image loads only through the server's map (`opts.images`,
  docs/trackers.md 4c), and a prefix that isn't valid names nothing. An
  attachment's frame names its own message's parts, from its
  server-rendered link, and gets an image base, a control and an ask
  only once mailframe.js's `partBaseFor` has taken that prefix; with no
  valid prefix it names `data:` alone, never `/part/` nor `/img/`
  (viewer.js `frameScope`). The corpus records a check an engine can't run as skipped,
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
  `phone-pair`, `phone-app`, `phone-compose`, `phone-worker`,
  `phone-shell`, `phone-shell-worker`; `phone-app`
  and `phone-compose` are what `app` and `compose` become on the phone
  listener, their `worker-src` the push worker script's absolute URL,
  built from the guard's host; `phone-worker` is `default-src 'none'`,
  that script's alone), applied at
  the final header write (1xx writes are swallowed) and named in
  `Pneu-Policy` (and the process in `Pneu-Instance`, pneu update's
  readiness check); SVG is never `data`; a handler picks one with `usePolicy`
  or gets `app` for HTML and `data` otherwise. Never set a security header
  (`Clear-Site-Data` included: only `Auth.ArmClearSite` does, and on the
  phone listener `PhoneGuard.TakeClearSite`, both through the writer) in a
  handler; no route grants another origin anything, so `Checker.Check`
  fails any `Access-Control-Allow-*` header. Routes come only from the table (`routes.go` `Routes`): a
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

## Environment

- go 1.27, notmuch 0.40 and lieer 1.6 are installed. Per-account notmuch configs
  live in `~/.config/pneu/<account>/notmuch-config`; INSTALL.md is the
  operator doc. `scripts/test` runs Go and the JS suites together and
  prints only failures: quick (`-short`, no browser) by default, `--full`
  for the browser tests and the hostile corpus, `--repeat N` to prove a
  test steady (docs/agents/tests.md). Tests never touch those
  configs: `internal/testmail` builds fixtures in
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
  `scripts/ctaeval <account> [N]` and its twin `scripts/trackeval`
  (counted hosts and parameter names, docs/trackers.md) are the two tools
  that read real mail on purpose: ctaeval runs o's button heuristic over
  the account's recent HTML bodies read-only, in Chromium with all network
  blocked, bodies handed over the DevTools pipe (never HTTP), and never
  prints message content beyond link labels and hosts, nor an error's own
  words (docs/actions.md, "Evaluating it"). Keep it that way; test them on
  the fixture only.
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
  only in naming the phone's push worker in `worker-src` (docs/agents/phone.md).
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
  `phone-notify-test <name>` (the phone listener, docs/agents/phone.md; a client's
  daemon refuses them all,
  a server without one answers `phones off`), `push-reload <gen> <hash>` and
  `push-state <account>` (push sync, docs/agents/push.md; a client's daemon answers
  push off), `contacts-reload <gen> <hash>` and `contacts-state
  <account>` (contacts, push's twins; a client's daemon answers contacts
  off), whose only arguments are a decimal generation and 64 hex
  digits, or an account name, validated before any handler runs), both ends checking `SO_PEERCRED`
  for our uid, the directory 0700 and ours (`Lstat`, no symlink) or the
  server runs without it. `/open` starts no sync. A throwaway server
  (screenshots, the fixture server) sets its own `XDG_RUNTIME_DIR`, or a
  real `pneu open` could launch it.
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
