# gmi: working notes for agents

Part of the working contract in the root `AGENTS.md`, which says what pneu is and the rules that hold everywhere. This file covers lieer: the account lock, its semantics, the first pull, and what its output means.

- `pneu gmi <account> <args>` takes the account's flock (the engine's lock,
  waiting up to 10 minutes), sets `NOTMUCH_CONFIG`, cds to the lieer dir, and
  execs gmi with the lock fd inherited, so gmi holds the lock for its own life.
- lieer semantics that matter (verified against upstream docs): tags `inbox`,
  `unread`, `flagged`, `trash`, `spam`, `sent`, `draft` map to labels. Archive is
  `-inbox`. Trash is `+trash -inbox` — only one of inbox/spam/trash may be set.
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
