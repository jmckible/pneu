# Writing from the phone

Compose, reply and `/send` have been off the phone listener since step 3
(docs/phone.md, "Compose, reply, `/send`, `/addresses`"), waiting on two
questions that design left open: a draft id lost with the phone's storage
makes a resend a fresh send, and iOS suspends a Home Screen app with a
`POST /send` in flight. This is the design that answers them and puts
writing on the phone. Codex reviewed the first draft (2026-12-17); its
findings reshaped sections 2 to 6, and the review's numbers are cited
where a rule came from one.

## What the owner chose (2026-12-17)

- **Scope:** a new message, Reply and Reply All, with address suggestions
  and attachments (iOS's picker: Photo Library, Take Photo, Choose File).
  Not unsubscribe: a mailto unsubscribe is a send, and it stays off the
  phone. Not inline images: those stay the desk's.
- **Look:** iOS Mail's compose card (docs/phone-native.md's cues): its
  own page that rises from the bottom, Cancel at top left and an accent
  Send arrow at top right, To, then one "Cc/Bcc, From" row that opens
  into Cc, Bcc and From, then Subject, then the body. A glass compose
  button at the bottom right of the list, and Reply on the thread's
  strip, which opens a sheet: Reply, Reply All (until 2027-01-01;
  section 9).
- **Duplicates:** the server refuses a message identical to one the same
  account sent, or may have sent, in the last 24 hours, on the desk and
  the phone alike.

## Settled

### 1. A send outlives its request

Already true (compose.go, gmi.go `Send` → `Exec` → `run` under
`context.WithoutCancel` and `PushTimeout`): once gmi has started, a send
runs to its end whatever becomes of the request, and its outcome is
written over the reservation. A request that dies while waiting for the
account lock is `ErrBusy`, recorded rejected: nothing went out. A failed
result write leaves the reservation, which reads as unknown; a process
that exits mid-send leaves the same. A test holds the two cancellations:
after gmi started, `accepted`; while waiting, `rejected`.

### 2. Settling: the phone learns an outcome without sending

A missing record doesn't prove nothing went out: the original POST may
still be on its way in (parsing, the identity lookup, the reservation),
and a lookup by id alone can't tell an edited draft from the one that
went (review 1, 2). So the phone never asks "what happened to id X". It
asks the server to *settle* this draft as it stands:

`POST /send/settle` (desk table, `Phone`; `data`, `application/json`,
`no-store`; the same URL-encoded fields as `/send`) parses and prepares
the message exactly as `/send` does, up to the hash, and then, under the
send log's per-id lock and its `files` lock, the same step as
`reserve`. A form that doesn't prepare (a bad address, say, whose
refusal the page never saw) still settles, by its id alone: it needs
only an account of the server's and a `generatedIDRE` id, and its hash
matches no record (piece 2's review, 7).

| The log holds for the id | Answer |
|---|---|
| in flight (`inFlight`) | `{"state":"sending"}` |
| a record whose account and hash aren't this form's, or any but `rejected` and `closed` for a form that didn't prepare | `{"state":"changed"}` |
| accepted, this hash | `{"state":"sent","dest":…}` (the record's own; the page takes it only through `tri.threadPath` or as `/`) |
| accepted-no-local-copy, this hash | `{"state":"sent-no-copy"}` |
| unknown, or a reservation with no result | `{"state":"maybe"}` |
| `closed` | the record as it is; answers `{"state":"not-sent","id":"<another new id>"}` |
| nothing, or `rejected` | writes `closed` for the id (its hash `no-form` when the form didn't prepare), answers `{"state":"not-sent","id":"<a new generated id>"}` |

`closed` is a new result: nothing was sent under this id and nothing
ever will be. `reserve` treats it as a found record, never as free, and
`/send` answers it 409 "Not sent: this draft was settled; send it again"
(JSON on the phone: `{"state":"closed"}`, which the page settles). A
late original POST that reaches `reserve` after the settle is refused
there, so exclusion is atomic with the reservation, not ordered by
anything the page sees. The new id is minted by the server
(`newMessageID`), never by the page, and is what the page uses from
then on; the old one is dead for the record's 30 days, past which no
request from that page can still be in flight. A settle of an id
already closed answers not-sent again with another new id: the page
that lost the first answer is given one, and nothing is written.

**The draft's files stay in its box** (second review, 3 and 6). A
draft's outbox directory is its box, the 32 hex digits of its first id,
fixed for its whole life and kept in the draft (`box`). The phone sends
it as the form's `outbox` (exactly 32 lowercase hex; absent, the
`message_id`'s own, so the desk is unchanged), and `/send` loads from
that box and drops it once Gmail has the message; uploads, the held
list, thumbnails and discard name it too. A not-sent's new id changes
nothing on disk: nothing moves, so no answer lost between a move and
its retry, and no upload or discard racing one, can strand a file.
The hash doesn't carry the box.

`settle` never sends, never reads or touches the outbox, and holds `files`
only for its one read and write, `mu` never while taking `files` (the
log's order is `files` then `mu`; review 10). A log it can't read
answers 503 and the page treats that as no answer, never as
`not-sent`.

**Old drafts (review 6).** The page never settles a draft whose first
submit was 29 days ago or more, or is in the future: `sentBlock`
decides first, and such a draft is `maybe` without asking, since its
record may be pruned and `not-sent` would then be a lie. `sent` and the
first submit's `idAt` are kept apart from the pending flag (below) and
are reset only by a `not-sent`, which also gives the new id.

### 3. The phone posts by fetch, and the answer is JSON

A form navigation iOS suspends can come back as a bare error page in a
Home Screen app, with no way back to the draft. On the phone the card
posts the form URL-encoded with `fetch` (same-origin, `redirect:
'error'`, `Accept: application/json`). The handler answers JSON only on
the phone listener and only with that Accept; the desk's and a client
daemon's answers stay byte for byte as now (review 12: `/send` gets
types of its own, `composeTypes` plus `application/json` under `data`,
so `/compose` and `/reply` don't widen, and the daemon's pinned text
errors in `internal/client/hostile_test.go` still hold).

| Outcome | Status | Body |
|---|---|---|
| accepted (fresh or replayed) | 200 | `{"state":"sent","dest":…}` |
| accepted-no-local-copy, fresh | 502 | `{"state":"sent-no-copy"}` |
| accepted-no-local-copy, replayed | 409 | `{"state":"sent-no-copy"}` |
| unknown, fresh | 502 | `{"state":"maybe"}` |
| unknown or no result, replayed | 409 | `{"state":"maybe"}` |
| in flight | 409 | `{"state":"sending"}` |
| hash differs from the record | 409 | `{"state":"changed","error":…}` |
| closed | 409 | `{"state":"closed"}` |
| duplicate (section 4) | 409 | `{"state":"duplicate","error":…,"at":<unix>}` |
| busy (`ErrBusy`) | 503, `Retry-After: 10` | `{"state":"not-sent","error":…}` |
| rejected after reservation | 4xx/5xx as now | `{"state":"not-sent","error":…}` |
| refused before reservation (bad form, unknown account, read-only, prepare's error, no engine or log, the log unwritable, the server stopping) | as now | `{"state":"refused","error":…}` |

`not-sent` means the id was recorded rejected and is free; `refused`
means nothing was looked up, and the page keeps the id it had (review
8). A `refused` with a 4xx status is the form's own refusal: nothing
was reserved, and the card puts the draft back as it was before the
tap. A `refused` with a 5xx (the log unwritable after a reservation,
the server stopping) may have left a reservation, so it is not
terminal: `pending` stays and the draft is settled (piece 2's review,
8). On the phone a `message_id` that isn't `generatedIDRE` is
`refused`, never silently replaced. A body that isn't
`application/x-www-form-urlencoded` is `refused`.

### 4. The pending flag

The draft (localStorage, compose.js) gains `pending`: `{id, at}`, the
id the submit carried and when. iOS keeps localStorage when it kills an
app and drops sessionStorage, so the phone's state is here; the desk's
sessionStorage marker stays the desk's (review 5, 6).

- **Set** before the fetch goes out, in the same write that records
  `sent` and the first submit (`persistForSend`); a write that doesn't
  take blocks the send, as on the desk.
- **Kept** through every save: `current()`, `save()` and every
  re-creation of the draft carry `pending`, `sent` and `idAt` over;
  a test edits, saves and reads them back.
- **Read first:** a card whose draft has `pending` opens inert, says
  "Checking whether this was sent…", and settles before anything is
  editable or sendable.
- **Cleared** only by a settle or a send answer that is terminal:
  `sent` (the draft and the key are deleted), `sent-no-copy`, `maybe`,
  `changed` (the draft stays, with the desk's words, and its id keeps
  blocking), and `not-sent` (the draft takes the new id, `sent` and
  `idAt` reset, `pending` gone; the words "Not sent", and the draft is
  editable). `sending`, `closed` (settled next), `refused`, a transport
  error, a 503 and a timeout are not terminal; a 4xx `refused` or a
  `duplicate` answering the card's own send puts the draft back as it
  was before the tap (section 3).
- **Applied only if it still matches:** every async result names the
  draft key, the id and the `pending.at` it settled; if the stored draft
  no longer has all three (discarded, sent elsewhere, re-created), the
  result is dropped. Discard while pending is allowed, as on the desk; it
  drops the draft and that id's outbox, and a settle answering after it
  changes nothing.
- **Written only over the version read** (piece 2's review, 1): every
  write and deletion of a draft, by any phone page, is compare-and-write
  (the desk's stay the last writer's, as before piece 2: third review,
  6). The
  draft carries `rev`, which every write moves on by one, and `nonce`,
  32 random hex minted when a draft is stored where none was and kept by
  every write over it, so a draft deleted and made anew is never the
  same version (second review, 5). A page writes only while the stored
  draft's nonce, id, `sent`, `idAt`, `pending` and `rev` are still
  those it last read or wrote. A page that finds them moved writes
  nothing; a card takes the stored draft, keeping its own unsaved edits
  over it only when it is the same draft (its nonce) neither sent nor
  pending, and otherwise takes it whole and says the draft changed in
  another window (second review, 2). A card reconciles on every
  `storage` event for its key, on each return from hidden, and back
  from the back-forward cache, there behind any save of its own still
  waiting for the lock (third review, 3). Send sends only what the card
  showed at the tap, and Delete Draft deletes only the version and box
  its sheet opened on; another page's write since is shown, not sent or
  deleted, and the card says so (third review, 1 and 2).
- **One page at a time** (second review, 1): on the phone, each
  read-modify-write, deletion and prune of a draft, by any page (a
  save, the send's pending write, its answer, a settle's answer,
  Delete Draft, a reconcile's write), runs inside
  `navigator.locks.request('pneu:drafts', {mode: 'exclusive'})` and
  reads the draft again inside it, so two pages' checks and writes
  never interleave. A page's own saves keep their order (the lock's
  queue is first come, first served). A browser without Web Locks (iOS
  Safari before 15.4) saves as before but refuses Send: "Not sent: this
  browser can’t send safely from here (it has no Web Locks). Update it,
  or send from the desk." The desk keeps its synchronous path.
- **A form the server can read** (second review, 11): Send refuses,
  before anything is made pending, a form whose URL-encoded size is over
  the server's 4 MiB (`MAX_FORM`, `maxSendBody`, a test pins the two
  equal), and says so on the card, so a settle can always parse it.

**Who settles, and when (review 7, 9).** The local inbox's shell may not
read localStorage (docs/agents/phone.md) and loads no compose code, so
it settles nothing: a pending draft waits for the first online phone
page. On every online phone page (lists, threads, the card),
compose.js's phone half looks for pending drafts after the page's stream
has said hello (resume.js), on the load and on each return from hidden:

- one settle at a time per draft, each request ended at 20 s, and at
  most one ask again waiting. Both are an attempt's (its id and
  `pending.at`): an answer for an attempt the draft has since left is
  dropped, and the attempt it is on is asked about at once (second
  review, 8);
- `sending`: again after 2 s while the page is visible, at most 150
  posts in all for that id and `pending.at` (five minutes, the route's
  `Wait`), the cap checked before each post; then the draft is told as
  `maybe` once, while it is still the draft asked about, without
  clearing anything the server might still answer, and the card shows
  it even while its own send is out. Every return from hidden counts
  every draft afresh, from its next hello (second review, 9);
- a transport error, 503 or timeout: nothing changes, and the next
  return or hello tries again;
- a terminal answer on a list or thread: one toast that opens the draft
  ("Sent" deletes it and opens nothing). On a card, an answer for a
  version of the draft the card wasn't showing is taken with the stored
  draft whole, fields and all, never only its id and state (second
  review, 4).

Nothing in this path POSTs `/send`. A send only ever starts from a tap on
Send.

### 5. An identical message is refused for 24 hours

**What counts as identical** (review 4, 11): the account, To, Cc, Bcc,
Subject, In-Reply-To, References, the body as submitted, and each file's
id (its SHA-256, which is the outbox's name for it), name, type and
place, in order. Not the Message-ID, and not the From's display name:
the same words to the same people from the same account are the same
message. A body that differs by a trailing newline is a different
message; the case this exists for is the same draft sent again, which is
byte for byte. That is `outgoing.content(account)`, beside `hash`, which
doesn't change.

**The index:** `content` (hex) is a new field of the record. The log
keeps, in memory, content → the set of (id, reserved) whose record isn't
`rejected` or `closed` and was reserved in the last 24 hours. It is
built at open from every record on disk with a `content`, entries older
than 24 hours by `Reserved` skipped, and kept by the log's own writes: a
fresh reservation adds its entry; a record written `rejected` removes
only its own id's entry; a 24-hour expiry is judged by `Reserved` at
check time, apart from the 30-day pruning; Prune removes only the ids it
deletes. Records from before this build have no `content` and match
nothing.

**The check** runs inside `reserve`, under `files`, for a fresh
reservation only (a repeat is answered from its record as now): another
id with the same content and account reserved within 24 hours, its
record not `rejected` or `closed`, refuses the reservation. Nothing is
written for the refused id, which stays free: unchanged it is refused
again until the blocker is 24 hours old; edited it may go. The check and
the reservation are one step, so two fresh ids with the same content
can't both pass. On the desk the answer is the form's error banner,
409:

> Not sent: you sent this message at 2:02 PM, or it may have gone. Change
> something to send it again.

(The server's zone; "yesterday at 2:02 PM" past midnight.) Mailto
unsubscribes have no `content` and are never matched. Tests: A sent, B
the same content refused, C the same content refused (B never became a
blocker), across a reopen of the log too; a rejected A blocks nothing; an
A past 24 hours blocks nothing.

### 6. The phone listener's deadlines, for two routes

The phone listener reads a request for at most 30 s and writes one for
at most 30 s (`internal/phone`'s `ReadTimeout` and `WriteTimeout`). A
photo over cellular and a `gmi send` both outlast that. `PhoneHandler`,
for exactly `POST /send` and `POST /outbox/{draft}` (named, not "any
route with a long Wait": `/part/…/zip` stays at 30 s), sets the read
and write deadlines to now plus the route's `Wait` through
`http.ResponseController` before the handler reads the body; a
controller error is logged as a fixed category and the request goes on
under the listener's own deadlines. The SSE renewal stays as it is. A
test drives both routes over HTTP/1.1 and HTTP/2 with the listener's
limits shortened and a body that takes longer than them (review 13). The
page uploads one file at a time, as now, so a draft holds one long
stream.

### 7. Routes and pages

Gaining `Phone`, each named in docs/phone.md's list with this doc as its
reason: `GET /compose`, `GET /reply/{account}/{msgid}`, `POST /send`,
the four `/outbox` routes, `GET /addresses`, and the new `POST
/send/settle`. `TestListenerRoutes` pins them, and the exclusions in
`internal/web/phone_test.go` and `routes_test.go` lose them. Unsubscribe's
routes stay off.

- `compose` maps to `phone-compose` as now; its `referrer` stays
  `same-origin`, so the POST carries the Origin the guard requires.
- `phonePageRoute` takes the two compose GETs as pages, so a `none`
  launch, a HEAD probe and the shell's `move()` reach them (review 14).
- The outbox thumbnail stays an image load only (`DestImage`,
  `part-sandbox`): a test asks it as an image on the phone, and a HEAD and
  a non-image destination are refused.

### 8. The card

`compose.html` under `{{if .Phone}}` and `body[data-phone]` only; the
desk's page doesn't change (the harness pins it). The base template's
thread controls (Back bar, the strip) aren't drawn on the card (review
14). Built from the phone tokens and `phone-sheets.css`, text from the
type tokens, fields at 16px or more so iOS doesn't zoom.

- **Top bar:** Cancel (text, accent), the title (New Message, or the
  subject on a reply, one line), a paperclip, and Send (the accent arrow,
  disabled with no recipient, while files upload, and while a send or a
  settle is out).
- **Rows** with hairlines between: To; "Cc/Bcc, From: <account>",
  which a tap opens into Cc, Bcc and From (opened at load when any has a
  value); Subject; then the body, growing with its text. On a reply From
  is fixed, as on the desk.
- **Suggestions:** the desk's `/addresses` list, drawn as rows under the
  field (name over address), tapped to take.
- **Files:** chips under the body as the desk's, a thumbnail for images,
  each with its remove; the desk's states and refusals as they are. The
  picker has no `accept`, so iOS offers all three sources. A pasted or
  dropped image is attached, never inline: the phone makes no
  `[image: …]` line.
- **Quotes:** a reply keeps the desk's quote, `data-quote-from`'s
  sanitized extraction included (it takes the text part's quote's
  place); the quote's own insertion doesn't make
  the draft dirty, and none lands once a send has started.
- **No keyboard shortcut sends** (review 15): on the phone the native
  form submit is prevented, Ctrl/Cmd+Enter doesn't send, and Escape
  doesn't discard. Send itself is a button, and a press of it (a tap,
  or Enter or Space on it focused) is a deliberate press.
- **Cancel:** leaves at once if the draft is empty or unchanged since it
  opened, storing nothing but an edit still waiting for its save;
  otherwise the sheet iOS Mail shows: Delete Draft (destructive: the
  desk's Discard) and Save Draft (keeps it, leaves). The sheet closes
  by its grabber or a tap on its backdrop, as every bottom sheet of the
  house's does (`touch.sheet`, whose own Cancel shows only to the
  keyboard's focus); there is no Cancel row. Leaving
  goes back the way the card came: `history.back()` when this entry's
  state says it came from a phone page, else the last list.
- **Sending:** the title says Sending…, the fields are inert. Sent:
  `location.replace` to a reply's thread, or the last list for a new
  message, with "Sent" as the toast (`pneu:flash`). Anything terminal
  and not sent: the card stays, with the words in an alert at its top.
  A fetch that fails or a page hidden while it was out: settle (section
  4). Send refuses, in the card's alert, on a browser without Web Locks
  and for a form over the server's 4 MiB (section 4).
- **Deleted, then back:** a card whose draft was deleted (Delete Draft)
  and that comes back from the back-forward cache leaves at once, as
  Cancel would (second review, 10).
- **Draft keys** (review 15): a reply's draft is under its message's key
  whatever From says, as now; the phone takes the account from the key
  for a reply and from From for a new message, and Reply and Reply All
  share one draft as on the desk.
- **Motion:** the card rises over the page it came from and falls back
  on Cancel and Send (touch.js's transitions, a type of their own),
  nothing under Reduce Motion.

### 9. Entries

- **The list** (online, and the shell's floating controls): a glass
  button at the bottom right, square-and-pencil from `phone-icons`, to
  `/compose?account=<…>` by the desk's default rule. In the shell it is a
  way off the page, so it is `move()`; the shell's document stays
  mail-free and the same for every phone.
- **The thread's strip** (the owner's ruling, 2027-01-01, in place of a
  sheet of Reply and Reply All): one Reply, which opens
  `/reply/<account>/<msgid>` for the message the desk's `r` would answer
  at a tap. It is Reply All (`?all=1`, its icon and name), his default,
  where that would reach anyone Reply wouldn't: the server's word, by
  notmuch reply's own rule (`replyAllAdds`, `data-reply-all` on the
  phone's article; `TestReplyAllAddsAgrees` holds it to notmuch), his
  other accounts not counted. It is drawn again as the selected message
  changes (app.js `replySync`).
- **The More sheet** starts with the ways to answer the strip isn't
  showing: Reply, where the strip's is Reply All, and Forward
  (`/forward/<account>/<msgid>`; SPEC.md, "Forward").
- Nothing on a held row's sheet.

## Not in this build

Unsubscribe; forward (built since, 2027-01-01); inline images; composing in the shell without a
connection (its button goes online; only an online page keeps a draft or
settles one); a list of drafts (a saved draft reopens from Compose, or
from Reply on its message, as on the desk).

## Build order

1. **The server** (sections 1 to 3, 5 to 7): `closed` and
   `/send/settle`, the JSON answers, `content` and the index with the
   desk's SPEC.md words, the two routes' deadlines, the routes and page
   recognition, and their tests. Nothing on the phone shows an entry yet.
2. **The card** (sections 4, 8, 9): the template, the CSS, compose.js's
   phone half (pending, settling, the fetch send, tap-only), the entries,
   and phoneshot images of the card empty, with suggestions, with files,
   sending and checking.

## As built: piece 1

The server, as sections 1 to 3 and 5 to 7 say; nothing on the phone
shows an entry yet.

**Taken as written.** `closed` (sends.go) is a result `reserve` reads as
a found record; `/send` answers it 409 `msgClosed`, before its hash
check. `content` is a record field and `outgoing.content` sits beside an
unchanged `hash` (the same fields less the Message-ID, under a
`pneu-content` tag). The duplicate index is the log's, guarded by
`files`: built at open, added to by a fresh reservation's write, an id
taken out by its own rejected or closed record or Prune's delete, and
judged by `Reserved` at check time; `reserve` checks and reserves in one
step under `files` and writes nothing for a refused id. `POST
/send/settle` (`Server.settle`, `SendLog.settle`) parses with `/send`'s
`sendForm`, prepares, takes the id's lock and then `files` for one read
and one write, and answers the table; a not-sent answer carries
`newMessageID`'s id. `/send` on the phone with `Accept:
application/json` answers section 3's table (`sendAnswer`, `sendJSON`);
its route has `sendTypes`, `/compose` and `/reply` keep `composeTypes`.
`phoneDeadlines` sets both deadlines to the route's `Wait` for exactly
`POST /send` and `POST /outbox/{draft}` (`phoneLongRoute`, by name), and
logs a fixed line if the controller refuses. The routes carry `Phone`,
and `phonePageRoute` takes a `compose`-class HTML GET as a page.

**Readings and departures.**

- `changed` is said only of a record that may have gone out (accepted,
  no local copy, unknown, a reservation with no result). A rejected
  record settles not-sent whatever its hash, since nothing went out
  under the id; a closed one answers closed whatever its hash.
- Settle needs the send log, not the sync engine: it never sends. It
  refuses a read-only account as `/send` does.
- A body that isn't URL-encoded is 415 `refused`, on `/send` on the
  phone (JSON or not) and on the settle anywhere. On the phone a
  `message_id` that isn't `generatedIDRE` is refused with or without
  JSON; the desk still mints one.
- The JSON bodies are exactly the table's: `sent-no-copy`, `maybe`,
  `sending` and `closed` carry no `error` (the card has the desk's
  words); `dest` has no `#sent`.
- Adding JSON to `/send`'s route would have made the client daemon's own
  link errors there JSON (`writeLinkError` chose by the route's types).
  It now answers text on any route with the compose class, so the
  daemon's answers are as before; that is the one change outside
  `internal/web` (`internal/client/proxy.go`).
- Expired index entries are also dropped from memory, at check time and
  in Prune; they block nothing either way.
- A fresh reservation whose write fails after its rename is in the
  index, as a reopen would find it (changed by the review fixes below,
  Codex 4; it first added none).
- The deadlines are set in the route's own handler inside the phone's
  mux, so a request the mux only redirects gets none.

**Which test holds what.**

- Section 1, both cancellations, through a real engine on fakegmi:
  `TestSendOutlivesItsRequest`.
- The settle table at the log (every row, closed refusing a later
  `reserve`, an unreadable record, a failed write):
  `TestSendLogSettle`; over the phone listener, with the late POST
  refused on the phone and the desk, the 503, no send and no outbox
  read: `TestPhoneSettle`.
- The JSON table, every row, and the desk's and a phone's non-JSON
  answers unchanged: `TestPhoneSendJSON`; the client daemon's text
  errors on `/send`: `internal/client`'s hostile case "//evil Location".
- Duplicates: A, B, C across a reopen, and an edited B going:
  `TestSendLogDuplicates`; rejected, closed, unknown, no result, 23 and
  24 hours, and Prune: `TestSendLogDuplicateBlockers`; one of many at
  once: `TestSendLogDuplicateRace`; the desk's words, "at" and
  "yesterday at": `TestSendDuplicateWords`.
- Section 6, over HTTP/1.1 and HTTP/2 with the listener's own limits on a
  fake clock (an upload and a send that outlast them, a send whose gmi
  outlasts the write limit, each cut off at its route's Wait, and a settle
  cut off at the listener's): `TestPhoneLongRouteDeadlines`.
- Section 7: `TestListenerRoutes` (the three sets, the exclusions),
  `TestPhoneNavigationAndHead` (the compose GETs are pages, the
  thumbnail takes no HEAD), `TestRouteTable` (JSON on a form's route is
  `/send`'s alone; the outbox on loopback, the link and the phone),
  `TestPhoneComposePages`, `TestPhoneOutboxThumbnail` (an image load
  only: document, no destination and a launch refused, HEAD 405).

### Review fixes

Two reviews of 2518d16 (Codex on the send log, settle and JSON; a second
reviewer on admission, deadlines and routes), with the owner's rulings.
Pieces 1 and 2 land together, so the compose routes being on the phone
before the card exists (the second review's item 3) ships as one change
and needs no code.

- **An unreadable record at open (Codex 1).** `buildIndex` no longer
  skips one: a record it can't read or parse, a `.json` that isn't a
  regular file, or a listing that fails makes the log `unsure` for its
  life. The server still starts; every fresh reservation (desk, phone,
  unsubscribe) and every settle that would close an id is refused
  (`errUnsure`: `/send` 503 "Not sent: pneu couldn't read its send log.",
  `refused` on the phone; the settle's 503), and a repeat with a readable
  record is answered from it. The log line names the file (a hash) and a
  fixed category. Records without `content` are read as before.
  `TestSendLogUnsure` (malformed, another id, unreadable, not a file;
  legacy), `TestPhoneSendUnsure`.
- **Two logs on one directory (Codex 2).** No process-wide lock already
  covers the server's life (the attention store's is optional, and two
  servers on one state with different ports are possible), so
  `OpenSendLog` flocks `sends.lock` in the directory before Prune and the
  index, a second open is refused, and `serve` closes the log at its end.
  `TestSendLogLock` (a refused open prunes nothing; Close lets the next
  in; a symlinked lock refused).
- **A failed rejection write answered not-sent (Codex 3).** `record`
  returns its error; a rejection that isn't durably on disk answers the
  phone 503 `{"state":"refused"}` with "pneu couldn't record this send's
  outcome.", not terminal, so the page keeps its id and settles. The
  desk's answer is unchanged. `TestPhoneSendUnrecorded` (before the
  rename and after it).
- **The index and the disk after a failed sync (Codex 4).** `write`
  reports whether its rename landed, and reserve, record and settle
  update the index whenever it did, while still returning the error. A
  reused rejected id takes its old content's entry out.
  `TestSendLogWriteLanding` (reservation and rejection, before and after
  the rename, before and after a reopen; a reused id).
- **Prune and an unreadable pinned record (Codex 5).** Prune checks the
  file's name against the ids in flight and pinned before reading it,
  and keeps it whatever it holds. `TestSendLogPruneProtected`.
- **Upstream JSON on `/send` through a client (Codex 6, second review
  2).** `Checker.Check` refuses `application/json` on a route with the
  `compose` class unless `Phone`. `TestFormRouteJSON`; `internal/client`
  hostile cases "JSON on /send" and "JSON on /send, refused".
- **An unguarded `Wait` (second review 1).** `phoneDeadlines` sets
  nothing when the route's `Wait` is no longer than `PhoneWriteWait`.
  `TestPhoneDeadlines` holds `phoneLongRoute` to exactly the two routes
  over the whole table, each `Wait` past the listener's, every route's
  recorded deadlines to its own `Wait` from now (none on any other), and
  the guard.
- **A refused upload drained under ten minutes (second review 4).** The
  deadlines were already set only past admission (inside the mux); an
  upload's now also wait for a valid draft id.
  `TestPhoneDeadlinesAfterAdmission`: a trickled sessionless `/send` and
  a session's upload to a bad draft id are cut at the listener's limit.
- **The controller-failure line (second review 5).** It says which
  deadline was kept: read, write, or read and write. `TestPhoneDeadlines`
  reads it and holds it to the route's pattern, no path or query.
- **A send in gmi held up Close (second review 6).** On the phone
  listener `/send` runs from the reservation on in a goroutine of its
  own (`sendLogged`), and the handler returns at once when the
  request's context ends (a 503 to a connection that is gone); the send
  goes on and records its result. A panic there is logged and re-raised
  in the handler if it is still waiting. The desk is unchanged.
  `TestPhoneSendApart`.

**Tests that could pass against wrong code**, each now checked against
the mutation named, made in place and reverted:

- `TestPhoneSettle`: every settle call is held to sending nothing
  (fails on a settle that sends); a real uploaded file's directory keeps
  its mtime (fails on a settle that loads the outbox); both `not-sent`
  answers are held whole, 200 and a new id (fails on a 201).
- `TestSendLogDuplicateBlockers`: A replayed at 23 hours still expires
  at 24 from its reservation, before and after a reopen (fails on an
  index keyed by `Submitted`); two ids under one content, Prune deleting
  one, with a removal that fails (fails on dropping the whole bucket, and
  on unindexing a record still there).
- `TestSendLogDuplicateRace`: exactly 15 duplicates of 16, with the
  winner's write held until every other has reached the check (fails on
  a write outside `files`).
- `TestSendLogSettle`: the id is free again after a failed settle write
  (fails on a settle that keeps its id lock); a settle that landed but
  didn't sync reads closed; a settle and a send of one id at once never
  both go (fails on a settle with no id lock and its read outside
  `files`).
- `TestPhoneSendJSON`: a bad id without JSON is refused too and nothing
  sent (fails on minting one); JSON only to exactly `application/json`
  (fails on `strings.Contains(Accept, "json")`); the desk takes any body
  type as before (fails on a desk 415).
- `TestSendOutlivesItsRequest`: a cancel while waiting for the lock
  answers within 2 seconds (fails on a wait that ignores it).
- Origin and session over the whole table: `TestPhonePostOrigin` (fails
  on an exemption for `/send` and `/outbox`), `TestPhoneSessionRoutes`
  (fails on `/send/settle` or `/addresses` taken as `Pairing`).

### Second review fixes

Codex's review of 8ef22a5, with the owner's rulings. Each test below was
checked against the mutation named, made in place and reverted.

- **A record missing a field let a duplicate through (1).**
  `parseRecord` is the one reading of a record, at open, in `read` and
  in Prune: it must name the id its file is, and hold account, hash,
  reserved and submitted, with a result none or one of the five; one
  that fails is unreadable, so the log is unsure. A record without
  `content` is valid. `TestSendLogUnsure` (no reservation, a null one,
  no submit, no account, no hash, another result; fails without the
  reserved check).
- **Shutdown abandoned a detached send (2).** The server's send gate
  (`sendGate`) admits each `/send`, desk and phone, from before its
  reservation to its end. `serve` calls `StopSends` as shutdown begins:
  a fresh reservation is refused with nothing written (`errStopping`:
  503, `Retry-After`, the busy words; the phone's `refused`, not
  terminal), a repeat is answered from its record. `CloseSends`,
  deferred on every exit path in place of the log's own Close, joins
  the sends admitted for up to `SendWait` + gmi's `PushTimeout`
  (`Engine.PushTimeout`, new) + 30 s from the stop, then closes the log
  and releases `sends.lock`. The phone listener's removal runs on its
  own goroutine as before and never waits on it. `SendLog.Close` makes
  every later write fail (`errLogClosed`) and its Prune remove nothing.
  `TestSendsStop` (the refusals, the repeat, the join with result, files
  and view bump, the lock free after; fails on an ignored `admit` and
  on a join that doesn't wait), `TestSendsStopPastWait` and
  `TestSendLogLock` (a closed log writes and prunes nothing; fail
  without the closed check).
- **A panic left the draft in flight (3).** `sendLogged` holds a fresh
  id until its result is recorded (`record`, which releases it); a
  panic before then releases it in a deferred call, once, and the
  reservation stands. `TestPhoneSendJSON` settles it `maybe` on the same
  server, then replays and reopens (fails without the release), and a
  panic after the record leaves another holder's id in flight (fails on
  releasing again).
- **Startup Prune erased the evidence (4).** Open builds the index, which
  reads every record, before Prune; and Prune never removes a record it
  can't read, at open or later: it keeps it and sets `unsure`, logged
  once. The ruling named startup; a later Prune deleting it would only
  move the loss to the next restart, so the rule is Prune's. An
  unreadable record now stays until someone removes it.
  `TestSendLogUnsure` ("malformed and old": kept, one log line; fails
  on Prune first and on a Prune that removes it), `TestSendLogPruneProtected`
  (a later Prune keeps it and the reopen is unsure).
- **Prune raced a new in-flight id (5).** The removal rechecks the
  name against the ids in flight and pinned holding `mu` through the
  removal (`files` then `mu`). `TestSendLogPruneRecheck`: a reserve and
  a settle taking the id in `beforeRemove` find the old record (fails
  without the recheck).
- **Two Accept fields selected JSON (6).** JSON only to exactly one
  Accept field, exactly `application/json`. `TestPhoneSendJSON` (both
  orders of two fields, and the same field twice; fails on
  `slices.Contains`).
- **`TestPhoneSendApart` never closed a connection (7).** It now sends
  over a real HTTP/1.1 connection that the client closes while gmi
  runs: the handler ends, and once the send is joined it has recorded
  accepted, dropped its file and bumped the view (fails on a send that
  stops after recording).
- **`TestSendLogUnsure` never retried a rejected id (8).** It retries
  and settles a rejected id on an unsure log (both refused, the record
  as it was; fails when either skips the unsure check for a found
  rejected record), and the legacy record is from an hour ago and
  survives the reopen.
- **Contention tests on sleeps (9).** `TestSendLogDuplicateRace`: the
  first write waits until all 16 ids are in flight and finds `files`
  held; exactly one write (fails on a write outside `files`). The settle
  race in `TestSendLogSettle` is two fixed orders: the settle's closed
  write makes the send `errInFlight` and the record is closed; the
  reservation's write makes the settle `sending`, the record is the
  send's, and a later settle answers sent (fails on a settle without
  the id lock). `waitFor` is the barrier: it spins on state, with a
  5-second failure bound.

## As built: piece 2

The card, the pending flag and settling, and the two entries: sections
4, 8 and 9.

**Taken as written.** `compose.html` draws the `card` template on the
phone (`Page.Compose`: no bar, no strip, no compose button) and the
desk's page as it was. compose.js's phone half is pure functions in its
exported top (`parsePending`, `answer`, `terminal`, `refusal`,
`matches`, `afterAnswer`, `stamp`, `putDraft`, `removeDraft`,
`cardFields`, `persistPending`, `pendingKeys`, `draftURL`, `cardBack`,
`splitAddress`, `Settler`) and the card's wiring
in `init`. app.js calls `Pneu.compose.settleAll` from resume.js's
`hello`, with `flash` for a toast on a list or a thread, opens the card
through `Pneu.compose.openCard`, draws the list's `#to-compose` and the
strip's Reply, whose sheet is `touch.sheet` with `replyItems`. The
shell's `#to-compose` is shell.js's `write()`, a `go` to `/compose`.
The icons (attach, compose, reply, reply-all, send) joined the one set,
and the shell's own 16-unit paperclip went with them.

**Readings and departures.**

- `pending` is set by `persistPending`, not `persistForSend`: the same
  write of `sent` and `idAt` read back, without the desk's
  sessionStorage marker (section 4 keeps that the desk's). The draft
  also keeps `told`, the last terminal state, so a draft opened later
  says it, and `reply`, In-Reply-To and References, so a settle from a
  list posts what the send did.
- "Kept through every save": the card doesn't save at all while
  `pending` is set. Its fields are inert then, and a settle on another
  page may have cleared what the save would write back; the stored
  draft is the draft until an answer lands.
- A 4xx `refused` and a `duplicate` answering the card's own send
  restore `sent` and `idAt` as they were before the tap and drop
  `pending`: that send reserved nothing, and keeping `pending` would
  leave a draft with a bad address inert for good. A 5xx `refused`
  keeps `pending` and is settled. To a settle none of them changes
  anything.
- The page mints no id: a `closed` answer to the card's send is
  settled, and the settle's not-sent carries the server's new id
  (section 2).
- A not-sent answer to `/send` itself (the busy 503 included) is
  terminal by its body, as the table says, whatever the status.
- The 150-ask cap is counted per draft, id and `pending.at` in the
  page; a new page, and a return from hidden, counts afresh, so the
  server's five minutes, not the count, is what really ends `sending`.
- Motion: the tap that opens the card writes `pneu:from` as `{at, card,
  back}`; the card reads it once into its history entry (`cardFrom`),
  so Cancel goes back by `history.back()` only to the page that opened
  it, else `location.replace` to the last list. The card's leaving
  writes `pneu:pop` as `{at, fall}`, and the page it lands on falls the
  card off within `POP_MS`, gone back to or replaced. The shell's
  button writes no handoff (the shell keeps to its own session keys),
  so the card doesn't rise from the shell: it comes in as any page
  the shell moves to.
- The files sit under the subject, above the body, not under it: the
  body grows from 40% of the screen, and chips under it were off the
  first screen as soon as anything was attached.
- The Cc, Bcc and From rows are folded in the server's markup too, and
  the paperclip and arrow drawn there, so a slow load doesn't flash the
  open rows or empty buttons before compose.js runs.
- The Cancel sheet's own Cancel is the house sheet's, closed by the
  grabber or the backdrop as every bottom sheet's; no new kind.

**Which test holds what.**

- The card's markup: no bar, strip or compose button; the top bar's
  four controls, nothing a submit, the folded rows, no `accept`, no
  field styled inline; the desk's page not the card:
  `TestPhoneComposePages`. The desk's pages unchanged: the harness
  pages and the list goldens (only asset hashes moved), and the desk's
  `/compose` and `/reply` bytes, pinned from the build before the card
  (`TestDeskComposeGolden`, testdata/compose).
- `pending` parsed only as the draft's own id on a sent draft, `told`,
  `reply` and `rev` validated: "parseDraft: pending only…"; set and
  read back or no send: "persistPending…"; the version and its writes:
  "stamp…", "putDraft and removeDraft…"; answers read: "answer…"; what
  clears: "terminal…", "refusal…"; what each answer leaves:
  "afterAnswer…"; the match: "matches…"; the posted form:
  "cardFields…"; the timings each its own number; the words; `/send`
  and `/send/settle` each posted in one place (all web/compose.test.js).
- Settling: one at a time and none while the card's fetch is out;
  `sending` asked again 2 s later only while visible, 150 times then
  maybe with nothing cleared; transport errors, timeouts, 503s,
  refused and foreign pages change nothing; an answer for a draft
  discarded, re-sent or settled since is dropped; sentBlock first;
  nothing posts `/send`: the "Settler: …" tests.
- The entries and sheets: Reply's place on the strip, in both engines
  (hostile `page-phone-strip-icons`, `page-phone-strip-unsorted`);
  `replyItems`, `draftItems` and the words they pick (web/touch.test.js); the shell's control and its one `go`
  to `/compose` (`TestPhoneShell`, `TestWorkerPairsAgree`,
  web/shell.test.js's element list); rise and fall:
  "revealType: the card rises…"; the same transition rules in both
  sheets: `TestShellTransitions`.
- Images: `scripts/phoneshot` on the fixture (empty, light and dark, a
  reply, suggestions, files, sending, checking, the Cancel sheet, the
  list's button, the strip and its Reply).

- The card's wiring, compose.js run whole in a vm against a fake DOM,
  two pages sharing one localStorage with its storage events, fetches
  answered by hand, a clock, visibility, pagehide and pageshow
  (web/card.test.js): each rule in "Review fixes" below names its test
  there. app.js's Reply and its hello are cut out of app.js and
  run there too; the shell's compose button is web/shell.test.js's.
- The card's CSS and the list's button: no `!important`, no literal
  colour, type tokens only, typing fields at 16px or more, the list's
  foot clearing the button: `TestCardCSS`.

**Not held by a test:** the card's look and motion (the screenshots
and the device); the `dead` guard on the shell's compose button, whose
removal changes nothing a test sees, since `go()` refuses once retiring
too; and `tri.threadPath` in the card's own `took`, which `answer`
already applies to every `dest` (a test fails with both gone).

**Verify on the device.**

- The keyboard: To's suggestions as rows above it, a tap taking one;
  no zoom on any field; the body growing under the caret.
- The picker offering Photo Library, Take Photo and Choose File; a
  photo's chip and thumbnail; a pasted screenshot attached.
- Send with the network off, and with the app swiped away mid-send:
  the card opening "Checking whether this was sent…", then the answer;
  a list's toast opening the draft.
- Rise from a list and a thread, fall on Cancel and on Send; none with
  Reduce Motion on; the shell's button going online.
- Reply and Reply All from the strip's sheet answering the message `r`
  would.
- The strip at 320pt (an iPhone SE's width) with Reply on it: its
  buttons come to about 39pt wide; check each still takes a tap
  cleanly.
- A list scrolled to its foot: the last row above the compose button
  (the phoneshot `list-write-bottom` shows it on Chromium).

### Review fixes

Two reviews of the piece, a Codex pass and an independent reviewer,
with the owner's rulings. Each finding, what was done, and the test
that holds it (web/card.test.js unless named).

1. **A second card could write a sent draft back unsent.** Every write
   and deletion is compare-and-write over the version the page last
   read or wrote (`putDraft`, `removeDraft`, `rev`; section 4); a card
   reconciles on `storage` and on return. "putDraft and removeDraft…"
   (compose.test.js); "a stale card never writes over a draft another
   card has sent…", "a stale page's edits are kept over a draft never
   submitted…", "a card open beside another takes each of its
   writes…", "a card that missed the writes while hidden…".
2. **A list winning the settle left the card inert.** The same
   reconcile. "a list that settles first…".
3. **A hidden send stuck on Sending….** A terminal answer from a settle
   retires the card's own fetch, whose late answer is nobody's. "a
   hidden send settled by the card's own hello…", "a list that settles
   first…".
4. **A restored From not shown.** `take` redraws the folded address. "a
   restored From is what the folded row says…".
5. **A new id stranded the draft's files.** (Superseded by the second
   review, 3 and 6: nothing moves.) The server moved the draft's outbox to the new id before not-sent answers; a failed move
   is a 503; a closed id settles to not-sent again; the page mints no
   id and redraws thumbnails and asks the new outbox what it holds.
   `TestSendLogSettle`, `TestPhoneSettle`, `TestOutboxMove`; "a
   not-sent's new id: the chips' thumbnails…", "the card's own send
   answered closed is settled…".
6. **Discard could bring the draft back.** Discard retires the send,
   zeroes the save timer, and nothing writes the draft again. "Delete
   Draft while the send is out…".
7. **A lost validation refusal locked the draft.** Settle closes an id
   without a valid form (section 2). `TestSendLogSettle`'s no-form
   cases, `TestPhoneSettle`'s unprepared form.
8. **A 503 refused was taken as a refusal.** Only a 4xx is (section 3).
   "refusal…" (compose.test.js); "the card's own send refused: a 4xx
   puts the draft back…; a 503 keeps it pending…".
9. **Back from the cache after Cancel, a dead card.** A persisted
   pageshow resets leaving, retires a send that was out and retakes
   the stored draft. "Cancel, then back from the cache…".
10. **The retry cap and the stale answer bypassed.** One ask again
    waiting per draft, the cap before each post, its maybe told once
    and only for the draft asked about, a return counting afresh.
    "Settler: sending is asked again…", "Settler: the 150th sending is
    maybe at once…", "Settler: the cap's maybe is told only while…"
    (compose.test.js); "sending is asked again every 2 s with hellos
    between…".
11. **Removing the last uploading file left Send off.** "removing the
    file still uploading lets Send go again".
12. **A late quote after a send.** The first try ends quote work for
    good. "a slow quote never lands once a send has been tried…".
13. **Enter or Space on a focused Send.** No change: a deliberate press;
    section 8 says "no keyboard shortcut sends". "only Send's tap
    sends…" holds the shortcuts.
14. to 17. **Tests that passed wrong code.** The real fetch adapters:
    "the send's fetch…", "the settle's fetch…"; 150, 2 s and 20 s each
    asserted alone with hellos between and an abort then a return;
    restoring a submitted draft, twice: "a submitted draft reopens as
    sent under its id…"; the id-only change: "Settler: an answer is
    taken only while…"; the toast's words: "a list's toast for each
    answer, in its words…"; the shell's button: "compose goes online to
    /compose…", "compose's tap ends a pull" (shell.test.js).
- **The desk's `#sent` handler ran on the phone.** It is the desk's
  alone. "a #sent on the phone is nobody's…".
- **Cancel on an untouched reply stored a draft** (the fetched quote
  made it differ from the server's). It stores none. "Cancel on an
  untouched reply whose quote came by fetch…".
- **The card didn't refuse a bar.** `TestPhoneComposePages`'s card()
  refuses `id="bar"`.
- **The toast's Open from a key with dot segments.** `draftURL` refuses
  them and `openCard` goes only to a card's path on this origin.
  "parseKey and draftURL…" (compose.test.js); "openCard goes only to a
  card's path…".
- **The strip at 320pt; Cancel from the shell's card.** No change: the
  first is in "Verify on the device", the second lands on the last
  online list as designed.
- **The rules no test held.** Native submit, Ctrl/Cmd+Enter, Escape:
  "only Send's tap sends…"; no send before the pending write: "no send
  unless the draft with pending is stored first…"; no save while
  pending: "a card whose draft is pending opens inert…"; the fetch's
  redirect and Accept: "the send's fetch…"; an answer only for the
  draft sent: "an answer to the card's send is taken only while…", "a
  send that doesn't say, over a draft another page has settled…"; the
  busy wiring and inert fields: "while the send is out the card is
  Sending…"; the thread a sent card goes to and the way back: "sent:
  the thread the answer names…", "Cancel goes back by history only…";
  settling from every hello and only on the phone: "every hello of an
  online page's stream settles…", "settling is the phone's…"; the quote:
  12; paste and drop: "a pasted or dropped file on the card is
  attached…"; Reply against Reply All: "the strip's Reply and the
  More sheet's…"
  (app.js's sheet is now the named `replySheet`); the shell's button
  and its handoff: "compose goes online to /compose…"; the desk's
  compose bytes: `TestDeskComposeGolden`; the CSS: `TestCardCSS`.
- **The list's button over a row.** Scrolled to its foot the last row
  clears it: `#panes` keeps the floating controls' room
  (`TestCardCSS`, and the `list-write-bottom` shot). At rest it floats
  over the rows, as a floating button does.
- **The Cancel sheet has no Cancel row.** The house's sheets close by
  the backdrop or the grabber; section 8 says so.
- A lost edit while the stored draft is pending is said in a toast, the
  card's alert saying Checking then; otherwise in the alert.

### Second review fixes

Codex's review of b797161, with the owner's rulings. Each finding, what
was done, and the test that holds it (web/card.test.js unless named).
The harness's `navigator.locks` is one FIFO queue per world, granted a
task later, and every draft write a phone page makes is checked to be
inside its hold (`afterEach`).

1. **Compare-and-write wasn't atomic across pages.** Every phone draft
   mutation runs under the `pneu:drafts` Web Lock and rereads inside it;
   no locks, no Send (section 4). "every draft write on the phone is
   under the drafts lock…", "a send and another card's autosave…", "a
   card with an edit not yet saved keeps it…", "without Web Locks the
   card saves but never sends…"; "Settler: an answer is written only
   under the drafts lock" (compose.test.js).
2. **A replaced draft took a stale card's fields.** Own edits are kept
   only over the same nonce, unsent; else retaken whole. "a card keeps
   its unsaved edits only over the same draft unsent…".
3. and 6. **The outbox move could strand files.** Removed: the box is
   fixed (section 2), `Outbox.move` and its 503 are gone. `TestSendBox`
   (each outcome, desk and phone, a repeat under another box, malformed
   boxes), `TestPhoneSettle` (nothing moves); "a not-sent's new id: the
   files stay in the draft's box…", "a new card's box is its first
   id's…"; "putDraft: a draft stored where none was gets a new nonce…",
   "cardFields…" (compose.test.js).
4. **A settle could adopt another card's id without its fields.** "a
   settle that answers for a version the card wasn't showing…".
5. **A deleted and recreated draft repeated a stamp.** `nonce` in the
   stamp. "a draft deleted and made anew is another version…"; "stamp:
   a draft's version, moved by its nonce, id, sent, idAt, pending or
   rev, each alone…" (compose.test.js).
7. **An old held-files answer undid a new one.** Only the latest ask,
   for the outbox it asked, counts. "only the latest ask of the files
   held counts…" (its load-time ask included: the generation is declared
   before `take`'s first call).
8. **An old settle suppressed a new attempt's recovery.** By attempt.
   "a settle out for an attempt the draft has left…"; "Settler: an
   answer for an attempt the draft has left asks about the one it is
   on…" (compose.test.js).
9. **The retry cap could be invisible.** The capped note shows over
   Sending…; a return resets every count. "the retry cap's maybe shows
   on a card whose own send never answered"; "Settler: a count is one
   attempt's…" (compose.test.js).
10. **A discarded card back from the cache was dead.** It leaves. "a
    card whose draft was deleted, back from the cache, leaves at once".
11. **An oversized form locked its draft.** Refused before pending. "a
    form past what the server reads is never sent nor made pending…";
    "formSize: the form as the server reads it…" (compose.test.js, which reads
    `maxSendBody` out of compose.go).
- **Tests that passed wrong code.** The stamp, each field alone, and
  the retry id: "stamp…", "Settler: a count is one attempt's…"; a
  second send live past the retired fetch's answer: "a retired send's
  late answer is nobody's, with a second send out…"; `/send` in any
  quoting and the inventory: "the source…" (compose.test.js), "nothing
  but Send's tap posts /send…"; every phone rule and each typing field
  (parsed from the card template, six): `TestCardCSS`.
- **Not fixed: the two `::backdrop` scrims** in phone-sheets.css keep
  their literal colours; `TestCardCSS` exempts them by name. The check
  over every phone rule also found `!important` on the phone's hiding of
  `#tube` and the key bar; it is gone, the rule taking the specificity
  of the one it overrides.

### Third review fixes

Codex's review of da1b128, with the owner's rulings. Each finding, what
was done, and the test that holds it (web/card.test.js unless named).

1. **Send could post a different draft from the one tapped.** The tap
   binds the send (`sendAsk`) to the card's version (its stamp: nonce,
   id, sent, idAt, pending, rev), its box and its whole form, and makes
   the fields inert until the lock is granted. Inside the lock, a stored
   stamp, a version or a form that isn't the tap's makes nothing pending
   and posts nothing: the card takes the stored draft and says it changed,
   for another tap. The card's own save waiting ahead of the tap moves
   the binding with it (`owned`), so it isn't a change. "Send sends what
   the card showed at the tap…" (a reconcile queued ahead of the tap
   under a held lock, a card the event never reached, and its own save
   ahead).
2. **Delete Draft could delete a replacement and its files.** The sheet
   (and Cancel's direct delete of an emptied draft) binds the version and
   box it opened on (`sheetAt`); Delete Draft refuses if either changed,
   or the stored draft did, takes the stored draft and says "Not deleted:
   this draft changed in another window. This is what was saved there."
   Its own save landing while the sheet is open moves the binding.
   "Delete Draft deletes the draft the sheet opened on…".
3. **Back from the cache could erase unsaved edits.** The card takes the
   stored draft under the drafts lock, behind any save of its own still
   queued, and keeps edits not yet saved over the same draft unsent
   (`mine`, `keep`, shared with the reconcile). "back from the cache with
   its save still waiting for the lock…" (the save asked for at hide;
   another card's save landing first; an edit whose save hadn't asked).
4. **A refusal on the card cancelled the autosave.** A Send refused
   before anything is pending (a block, a form past `MAX_FORM`, a store
   that won't keep it) saves the edits the tap took off the timer
   (`refused`), without pending. "a Send refused on the card keeps the
   autosave…".
5. **A retry timer was the key's.** An ask again is its attempt's
   (`Settler.wait` holds `{id, at}`): a timer the draft has left is
   retired and asks nothing when it fires, and holds back no ask about
   the attempt the draft is on, which a hello, a return or the card's
   own send starts. "an ask again is its attempt's: a list's timer never
   settles a send tapped since"; "Settler: an ask again is its
   attempt's…" (compose.test.js).
6. **The desk's reconciliation had changed.** The desk's save, submit
   and discard are as they were before piece 2 (4f025e1): the last
   writer's, with no rev or nonce, taking another window's write only
   back from the cache (`following`). `persistForSend`, `submitDraft`
   and `discardDraft` are the desk's again, with their old tests;
   compare-and-write, the lock and the nonce are the phone's. "the
   desk's drafts are the last writer's…".
7. **A recreated draft could inherit the old box.** A card whose save
   deletes its draft (cleared to the server's fields) takes its current
   id's box, so the next draft made there boxes its own files. "a draft
   cleared away and made anew takes a box of its own…".

- The card's back-from-cache retake now waits for the lock, so a test
  that reads right after a `pageshow` waits a task ("only the latest ask
  of the files held counts…").
