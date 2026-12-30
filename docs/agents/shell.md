# The Omarchy shell: the bar widget, status.json, the theme: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `shell/`, `manifest.json`, `install/`, the status.json writer, `brand/`.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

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
  whole, four bounded counts adding up to `unread`). A sorted account's
  `unread` is its tally's, so the four always add up to it; a tally that
  is late or never holds still leaves `attention` and `nowSenders` out,
  every account's too. Beside them, `laterThreads` (every thread in
  Later, read or not: the Later station's count, docs/inbox.md 6) and
  `laterMore` (only `true`, only beside it: an inbox past the snapshot's
  bound) and `laterUnread` (only `true`, only beside it: one of them is
  unread, the accent on the phone's Later count), counted from each sorted account's inbox snapshot, read beside
  the rest of the write; left out with no account sorted or a snapshot
  never still, and never holding back or failing the unread counts:
  once the rest is in hand the write waits for the snapshots at most
  `laterGrace` (a second), and one that misses it leaves all three out
  and, when it lands, asks for another write. The widget ignores them,
  and a client's own status.json doesn't carry them. The unread tally
  and the inbox snapshot are each one scan cached per account by
  notmuch `Revision` and that account's verdict generation
  (`Snapshot.Gen`), and a request joining a scan in flight takes its
  result only at its own revision and generation; the inbox snapshot is
  the lists' own, so a write reads it only when they haven't. The server rewrites it at startup, after every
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
