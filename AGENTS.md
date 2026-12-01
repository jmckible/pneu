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
  `pneu gmi <account> <args>` is the manual lieer run (`internal/gmi/AGENTS.md`);
  `pneu account add|auth|status` sets an account up (INSTALL.md step 5),
  and on a client runs on the server over SSH (`internal/remote/AGENTS.md`);
  `pneu push init` and `pneu account push <name> [--reconsent|--off]` set
  up push sync (INSTALL.md "Instant mail"; `internal/push/AGENTS.md`), the same way;
  `pneu peer add --stdin|list|remove` pairs other machines' clients (`internal/peer/AGENTS.md`);
  `pneu client pair <ssh-target>|unpair` makes this machine one (`internal/client/AGENTS.md`);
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
  sandbox flags, or CSP is verified against the hostile corpus before merge.
- Mutations are POST with Host and Origin checks. localhost is not a boundary:
  the default browser is also the daily browser, so every open tab can reach
  this port.
- Nothing writes to an account whose first pull hasn't completed
  (`Server.readOnly`): no tags, undo, mark-read or send. Its closing lastmod
  would swallow the write, and a resumed pull's label refresh would revert it.

## Where the rest lives

Each of these is an `AGENTS.md` beside the code it governs, and loads when you work in
that directory. Read it before changing that code from elsewhere, and before changing
anything it names.

- `internal/web/`: attachments and their viewers, the policy classes that own every
  security header, the app page's CSP, `/open` and its nonce, view generations, send
  idempotency, and how HTML bodies take the theme. `web/static` is governed from there too.
- `internal/gmi/`: the account lock, lieer's semantics and what a pull overwrites, the
  first pull, and what `gmi send`'s output means.
- `internal/notmuch/`: two notmuch behaviours that look like bugs.
- `internal/control/`: the control socket's command set and who may call it.
- `internal/peer/`: the peer listener and `peers.json`.
- `internal/client/`: the client daemon, the link and waking from sleep (`internal/link`,
  `internal/wake`).
- `internal/remote/`: server work run from a client over SSH (`cmd/pneu/accountremote.go`,
  `relay.go`, `accountstdin.go`).
- `internal/push/` and `internal/google/`: push sync, its state, the Google boundary and
  consent (`cmd/pneu/push.go`).
- `internal/update/`: versions and `pneu update`.
- `internal/callout/`: what `pneu agent` may hand to an agent.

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
  `scripts/ctaeval <account> [N]` is the one tool that reads real mail on
  purpose: it runs o's button heuristic over the account's recent HTML
  bodies read-only, in Chromium with all network blocked, bodies handed over
  the DevTools pipe (never HTTP), and never prints message content beyond
  link labels and hosts, nor an error's own words (docs/actions.md,
  "Evaluating it"). Keep it that way; test it on the fixture only.
- `~/.local/state/pneu/status.json` (0600, tmp+rename) is the bar widget's
  only input: unread inbox threads, five sender first names, per-account sync
  health, onboarding `state` and first-pull `progress`, `running`, `updated`. The server rewrites it at startup, after every
  sync or push, 500ms after a burst of tag writes, every 5 minutes, and with
  `running:false` on a clean stop; the widget calls it stale at 20 minutes.
  Each rewrite is also SSE `status` (the same doc), and `/events`' hello
  carries the last one: a client's status.json (version 2) is built from it.
  Never put the token, a nonce, or message content in it. The widget
  accepts versions 1 and 2.
- Theme contract: `install/pneu-theme` (installed as an Omarchy theme-set.d
  hook) writes only `color-scheme`,
  `--bg`, `--fg`, `--accent`, `--selection` to `~/.config/pneu/theme.css`;
  app.css derives muted/border/unread from bg/fg with `color-mix`. Don't add
  rungs to the hook or hardcode them in app.css.
  The hook also writes the launcher icon, the drawn mark alone in `--accent`
  (hicolor scalable only; launchers scale fixed sizes up on HiDPI and the
  pixel cut shows its blocks), from the copy of mark.svg INSTALL.md puts in
  `~/.local/share/pneu`: the hook runs as a copy and can't read brand/.
- The databases are split per account because one shared database would merge
  any message with the same Message-ID (mail between the accounts, CCs to both)
  into one tag set and the two lieers would fight over it. Don't merge them.
