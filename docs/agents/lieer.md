# lieer, sync, onboarding and sending: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/gmi`, the sync engine, the first pull and Reconnect, `/send`, `SendLog` and the outbox (`outbox.go`), `pneu gmi`.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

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
  way. No Go test binds 8080, whatever STUBGMI_ variables the suite is
  started with: every fixture that runs the stub or `testdata/fakegmi`
  clears them (and FAKEGMI_) and makes the stub's consent instant,
  which binds nothing (`testmail.StubEnv`), and a test of the browser
  consent then gives the stub a port of its own (`testport.Port`, as
  `STUBGMI_AUTH_PORT`). Suites side by side can't be given the same port;
  another program can still bind it, and the test then fails.
  `scripts/rehearse` leaves the stub on 8080, in its own network namespace.
  Every gmi run pneu starts sets `PYTHONUNBUFFERED=1`: its output is a pipe, and lines pneu acts on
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
  id until discarded, and from 29 days after its first submit compose.js
  won't submit it (`sentBlock`): with the record gone it would be a fresh
  send. The id is the message's Message-ID, which every recipient
  reads: `newMessageID` mints it on the fixed host `pneu.localhost`,
  never this machine's name nor an account's domain. `generatedIDRE`
  and compose.js's `ID_RE` still take any host, for the ids minted
  before that; narrowing them would replace a submitted draft's id.
  Mailto unsubscribes use the same log, keyed by
  account, message and mailto. Known limit: httplib2 (lieer's transport)
  resends a POST whose connection dropped, so one `gmi send` can send
  twice; that is lieer's, not patched here.
- `closed` is a fifth result (docs/phone-compose.md, section 2): nothing
  was sent under the id and nothing ever will be. Only `POST
  /send/settle` writes it, for an id with no record or a rejected one,
  under the id's lock and `files`, the step `reserve` takes; `reserve`
  treats it as a found record, never free, and `/send` answers it 409
  (`msgClosed`). A settle of a closed id writes nothing and answers
  not-sent with another new id. A form that doesn't prepare settles by
  id alone, its hash `noForm`, which matches no record: nothing or
  rejected closes, closed answers not-sent, anything else is `changed`.
  Settle never sends, never reads or touches the outbox, holds `files`
  only for its one read and write, and answers an unreadable log 503,
  never `not-sent`; the id it answers `not-sent` with is
  `newMessageID`'s, and nothing on disk follows it: the draft's files
  stay in its box (below). Every record but a mailto unsubscribe's carries
  `content` (`outgoing.content`, beside an unchanged `hash`: the
  account, recipients, subject, references, body and files, not the
  Message-ID). The log keeps in memory content → (id, reserved) for each
  record with a content that isn't rejected or closed, built at open
  (entries reserved 24 hours ago or more skipped), kept by the log's own
  writes (a fresh reservation adds its id, a rejected or closed one takes
  out only its own, Prune only the ids it deletes) and expired by
  `Reserved` at check time. `reserve` checks it for a fresh reservation
  only, under `files`, as one step with the reservation: another id with
  the same content reserved within 24 hours refuses it (`errDuplicate`)
  and nothing is written for the refused id, which stays free. Lock
  order is `files` then `mu`; nothing takes `files` holding `mu`.
- One `SendLog` on a directory at a time: `OpenSendLog` flocks
  `sends.lock` inside it (never replaced, no symlink) before the index
  and Prune, a second open is refused, and the lock is held until `Close`
  (`Server.CloseSends`, below); a write through a closed log fails
  (`errLogClosed`) and its Prune removes nothing. Open reads and
  validates every record before Prune runs. A record that can't be
  read, parsed or validated (`parseRecord`: the id its file names,
  account, hash, reserved and submitted all set, a result none or one of
  the five), or a listing that fails, never is skipped: the log is
  `unsure` for its life, and refuses every fresh reservation (desk,
  phone, unsubscribe), a rejected id's included, and every settle that
  would close an id, a rejected id's included (`errUnsure`: `/send` 503
  `msgUnsure`, the settle its 503); a repeat with a readable record is
  answered from it. Logged by the file's name and a fixed category,
  never the error's words. A record without `content` is valid. Prune
  never removes a record it can't read, at open or after: it keeps it
  and sets `unsure` (logged once), so a reopen finds it too.
  `write` says whether its rename landed, and the index follows the disk
  whenever it did, a failed directory sync included (reserve, record,
  settle); the error is still the caller's. `record` returns it: a
  rejection not durably on disk is not terminal on the phone (503
  `refused`, `msgUnrecorded`), the desk's answer unchanged. Prune never
  deletes the file of an id in flight or pinned, by its name, readable
  or not, and rechecks that holding `mu` through the removal (`files`
  then `mu`), so an id taken during its check keeps its record. On the
  phone listener `/send` runs from the reservation on in a goroutine of
  its own, and the handler returns as soon as the request's context
  ends; the send goes on and records its result (`TestPhoneSendApart`).
  The desk waits as before. A panic before a fresh send's result is
  recorded releases its id once (none after: the id may be another
  request's), and the reservation stands: unknown, settled `maybe`.
- Every `/send`, desk and phone, runs inside the server's send gate from
  before its reservation to its end, result, files and view bump
  included (`sendLogged`). `serve` calls `StopSends` as shutdown begins:
  no fresh reservation from then (`errStopping`, nothing written: 503,
  `Retry-After`, the busy words; `refused` on the phone, not terminal),
  a repeat answered from its record. `CloseSends`, deferred on every exit
  path, joins every send admitted for up to `SendWait` + gmi's
  `PushTimeout` + 30 s from the stop, and only then closes the log and
  releases `sends.lock`; a send past that finds the log closed and its
  reservation reads unknown. The phone listener's removal never waits on
  it.
- A draft's files wait in the outbox (`$XDG_STATE_HOME/pneu/outbox/`,
  docs/compose-files.md), in its box: the 32 hex of the draft's first id,
  fixed for its life, named by the form's `outbox` (exactly 32 lowercase
  hex, else 400 "Bad outbox." before anything is reserved; absent, the
  `message_id`'s own). `/send` loads from that box and drops that box;
  nothing moves or renames a box, and the hash doesn't carry it. Nothing about them but the manifest's shape is
  checked before the reservation, so a repeat is answered from the record
  whatever has become of them; a fresh send that fails on one is rejected,
  gmi never started. The outbox goes only once Gmail has the message
  (accepted, or accepted-no-local-copy). Bytes leave only with their draft:
  a send, a discard or the sweep, never a removed chip. A file's name or
  path is never logged.
