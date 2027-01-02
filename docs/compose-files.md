# Files in the composer

Design, settled 2026-12-15 and built ("As built", below, a piece at a
time). A message pneu sends can
carry files: attached from a picker, or, for an image, inline where it was
dropped or pasted. The body stays a plain-text textarea. Desk only: compose
isn't on the phone listener (docs/phone.md).

## What it does

- **Paperclip**, a button beside Send, opens the file picker (multiple).
  Each file is a chip under the body: name, size, upload progress, remove.
- **Drop.** An image dropped on the body goes inline at the caret. Anything
  else, or an image dropped elsewhere on the page, is attached. The whole
  page takes drops: unhandled, Chromium navigates to the file. Only
  `DataTransfer.files` is read; a URL dragged from a page is never fetched.
- **Paste.** An image on the clipboard goes inline at the caret. A paste that
  also has text stays a text paste.

## Inline images

An inline image is a marker alone on its line, `[image: shot.png]` (the form
Gmail's own text part uses), and a thumbnail among the chips. The text part
keeps the marker; the HTML twin (`quoteHTML`) has `<img src="cid:…">` there,
so a message with an inline image gets the twin even with no quote.

- A marker counts only on an unquoted line and only when it names one of this
  draft's inline images. Names are made unique within the draft. A quoted
  marker from earlier mail is text.
- The text decides. An inline image whose marker is gone is not sent and its
  chip is gone, so a picture deleted from the text can't go out. Undo brings
  both back, so the stored file stays until the draft goes.
- Edit with `document.execCommand`: `setRangeText` and `.value` spoil the
  textarea's undo history. In a quoted line the marker goes after that line,
  on one of its own.
- Inline types are PNG, JPEG, GIF and WebP, judged by the server from the
  bytes. Anything else, SVG and HEIC included, is attached.
- `<img>` gets a `width` (the image's own, capped) where Go can read the
  dimensions; Outlook ignores `max-width`, and a screenshot from a scaled
  display would fill the reader's window.

Declined: a `contenteditable` body showing the picture in place. It needs a
sanitizer on the way out and puts HTML in the draft, the re-render and the
send hash (PLAN.md, "Reply and compose, plain text").

### Inline images: the contract

Settled 2026-12-15 against piece 1 as built, before the build.

- **One rule for "in the text", written twice and tested on the same cases**
  (a testdata file both suites read): an inline entry is *placed* when some
  unquoted line of the body, trimmed, is exactly `[image: <its name>]`. The
  same marker twice shows the image twice, from one part.
- **The page's live manifest is the attached files and the placed images.**
  That is what is stored, posted, totalled, compared (`sameFields`), drawn as
  chips and asked about by `sendBlock`. An image whose marker is gone stays
  only in the open page's memory, for undo; a page that loads or takes a
  stored draft has no undo history and no such image. The server applies the
  rule again: an inline entry it can't place is neither sent nor hashed.
- **The name is settled before the marker.** The page makes the name one that
  `fileName` (outbox.go) leaves alone and that can't break a marker: no
  brackets, no control or line characters, short, unique in the draft among
  all its files, placed or not (`image.png`, `image-2.png`). An upload whose
  answer names it otherwise failed.
- **The page sniffs, the server decides.** A dropped or pasted image's first
  bytes say whether it is one of the four types, before any marker. The
  manifest takes `inline` only with a raster type, and a send checks that the
  bytes still are that type.
- **Where the marker goes.** On its own line at the caret, a line break added
  before and after only as needed. In a quoted line, after that whole line,
  never splitting it. The caret ends after it.
- **Undo.** Every script edit of the body while it has undo history goes
  through `execCommand`: the marker, the marker's removal, and the HTML-only
  quote when something was typed before it arrived. `.value` only on an
  untouched body or a restore. The field that had the focus keeps it.
- **An inline image's chip** is a file's chip that says it is in the text. Its
  remove button deletes its markers, undoably, and that is all it does.
- **Drop.** `dragover` and `drop` are taken over the whole page only when the
  drag carries files, so text still drops as text. While a file is over the
  page it says which it would be: the body marked for an image, the form for
  an attachment. A folder is refused with a message. The page's own
  thumbnails don't drag. During a send a drop does nothing, and still never
  navigates.
- **Paste**, in the body only: a clipboard with `text/plain` pastes as text;
  else its images go inline and its other files are attached.
- **The message.** A placed image makes the HTML twin, quote or none. The
  image's line becomes `<img src="cid:…" alt="<name>" width="…"
  style="max-width:100%;height:auto">`, the width the image's own up to 640,
  absent when it can't be read (WebP). `multipart/related;
  type="multipart/alternative"` holds the alternative first, then each placed
  image once: `Content-Disposition: inline` with the name as an attachment
  carries it, and a `Content-ID` unique to the message and entry, made from
  the draft id and its place in the list, since two names may share bytes.

## Where the bytes live

A file uploads when it is picked, not when the message is sent. localStorage
can't hold it, a file input is empty again after a failed send's re-render,
and on a client the slow upload stays out of the one request that must never
repeat.

- `$XDG_STATE_HOME/pneu/outbox/<draft>/<sha256>`, directories 0700, files
  0600, written whole (temp, fsync, rename). `<draft>` is the draft's box:
  the 32 hex digits of its first `message_id`, fixed for the draft's whole
  life. The form names it in `outbox`, exactly 32 lowercase hex (any other
  value, or two, is "Bad outbox."); a form without it, the desk's, is the
  `message_id`'s own. The desk's id changes only at a fresh draft, so its
  box is its id's; the phone's id changes at a settle's not-sent
  (docs/phone-compose.md section 2) and its box doesn't, so nothing moves.
  The send's hash doesn't carry the box: a repeat is answered from its
  record whatever box it names.
- **Bytes leave only with their draft.** Removing a chip takes the file out of
  the draft and nothing else: two names may share one sha256, and undo needs
  the bytes. The directory goes on discard, on an accepted send (a copy that
  failed to store included) and in the sweep, 30 days (`SendKeep`) after its
  last use: an upload, a check or a send. So there is no remove route.
- One lock per outbox orders an upload's rename, a check's touch, a send's
  read, a drop and the sweep. An upload streams to its temp file outside the
  lock. One that lands after its draft was discarded makes the directory
  again, and the sweep collects it.
- **The manifest** is the draft's `files`: `[{id, name, type, size, inline}]`,
  `id` the sha256, in localStorage with the draft and in one hidden field,
  `files`, as JSON. The server parses it strictly, and hands it back on a
  failed send's re-render, where it is the draft from then on. Every place
  that carries `FIELDS` carries it: current, server, sameFields, save,
  restore, submit. A draft holding only a file is a draft.
- An upload under way is in the stored manifest with no `id`. Restored, it is
  a chip that says it didn't finish, and it blocks the send until removed, so
  a message can't go out without a file its writer thinks is on it.
- A restore asks the server which of the draft's files it holds, and the rest
  say they are gone and block the send the same way, unless the draft was
  already submitted: Gmail may have had it and its answer been lost, so it
  goes to the server, which answers from its record or names the missing
  file (until 29 days from its first send: SPEC.md, "Sending is never
  repeated"). A draft whose id was replaced at 30 days has lost its files, by
  design.
- Discard drops the pending-send marker when it is this draft's, or the next
  draft under the key would take the discarded id back (a fault today, after
  a client's "didn't answer" page).
- Routes, loopback and peer, never `Phone`: `POST /outbox/{draft}?name=`
  (raw body; the name in the query, since the client strips `Pneu-*` headers;
  a `Wait` of minutes, since the client's timer covers the body going up),
  `GET /outbox/{draft}` (the ids held, as JSON; counts as use),
  `POST /outbox/{draft}/discard`, and `GET /outbox/{draft}/{id}`, the chip's
  thumbnail: raster types only, judged from the bytes, to an image fetch only,
  under `part-sandbox` as `/img` is.
- `web.Protocol` stays 2, as it did for the `/img` routes: these only add. A
  client too old to pass them answers 404, and the page says to update it.
- A file's name is the sender's own, but still a name: base name only, no
  control characters, bounded, and never logged.

Known and left: two windows on one draft overwrite each other's draft, as they
do today. With files, the worst of it is a send refused for a missing file.
A server rolled back to a build without files, under a composer left open,
would send the text alone; `pneu update` only goes forward.

## Sending

- `multipart/mixed` (the attachments) holding `multipart/related` (the inline
  images; its `type` parameter names the alternative) holding
  `multipart/alternative`, less any layer with nothing to do. Base64 in
  76-character CRLF lines. A name that isn't ASCII is RFC 2231's
  `filename*` with no plain `filename` beside it, which GMime (so notmuch)
  and Python's email would take instead; `Content-Type`'s `name` has the
  ASCII fallback.
- `outgoing.hash` covers each sent file's sha256, name, type and placement,
  length-prefixed as the rest, appended only when there are files: a record
  written by an earlier build must still match its draft.
- The hash comes from the manifest, and nothing about the files is checked
  before the reservation but the manifest's shape. So a repeat is answered
  from the record whatever has become of the files. Only a fresh reservation
  opens the bytes, checks them against their sha256, renders, and measures the
  result; a file missing or wrong, or a message too big, records `rejected`
  (gmi never started) and the page says which.
- Submitting while a file uploads is refused with a message, not queued.

## Size

The whole message is at most 25,000,000 bytes as MIME, about 18 MB of files.
The page refuses a file that would take the draft past 18,000,000 bytes of
files, the upload route refuses a longer body, and the rendered message's own
length is the rule, before gmi starts. Gmail's refusal would come after lieer's "sending message" line, which is `unknown`: the page
would say "may have been sent" and the draft would be stuck.

lieer sends the message base64'd inside JSON (`raw`), not through Gmail's
upload endpoint. Third parties put that route's limit at 5 MB. Measured
2026-12-15 with `pneu gmi <account> send -t`, one attachment of random bytes,
the stored copy compared with what was sent:

| File | MIME | JSON, about | Result |
|---|---|---|---|
| 12 MB | 16.2 MB | 21.6 MB | sent in 13s, intact |
| 18 MB | 24.3 MB | 32.4 MB | sent in 18s, intact |

Nothing larger was tried: 25 MB is Gmail's own limit. So lieer needs no patch.

## Build order

1. The outbox, its routes, the MIME (`mixed` only), the paperclip and chips.
2. Markers, drop and paste, and `related`, and the HTML-only quote without
   losing the undo history, now that a marker can be in the text.

Forwarding was left out here and came after (2027-01-01): `GET /forward`
only names the original's files, and the page, once it knows it has no draft
of that forward, asks for each with `POST
/outbox/{draft}/part/{account}/{msgid}/{n}`, whose answer is an upload's. The
copies are the page's own fields until something is edited (`serverFiles`),
so an untouched forward makes no draft; what it copied is the sweep's. A
file past the limits is a chip that says so, never left out in silence.

## As built: piece 1

`internal/web/outbox.go` (store, manifest, MIME part, routes), the send in
`compose.go`, the page in `compose.js`. What departs from the design, or
isn't plain from it:

- **The upload's answer is the manifest entry**, name and type included: the
  server cleans the name (`fileName`) and settles the type, and
  `parseManifest` refuses any entry that isn't its own answer, but for
  `inline`, which the page sets.
- **The type** is the bytes' for the four raster types, else the browser's.
  `multipart/*` and `message/*` go out as `application/octet-stream`: neither
  may be base64, so an `.eml` would break. Text that is valid UTF-8 says so
  in its part's charset.
- **Temp files are in the outbox's root**, not the draft's directory, so a
  discard doesn't wait for an upload or lose its rename. The sweep runs on
  opening and daily, on an upload's way past; last use is the directory's
  mtime. Temp files go after a day without a write, so a stalled upload's
  isn't swept from under it.
- **A damaged file reads as missing** ("pneu no longer has …"): the cure is
  the same. A fresh send with no outbox is `rejected` too.
- **At most 100 files**, page and server, so the manifest has a bound.
- **One upload at a time**: the browser allows six connections to the host,
  and the rest of the page needs some.
- **A stored entry that isn't whole keeps its chip and loses its id**, so it
  blocks the send rather than vanishing from it. It counts as attached
  whatever it says: an inline one shows only where the text has its name.
  The check on restore also
  runs on a failed send's re-render. With no answer the chips stand, and the
  send finds out.
- **A manifest that isn't one** is a single entry without an id, so it
  blocks the send too.
- **The draft's key is the form's**, posted as `draft_key` and kept by a
  failed send's re-render when it is one of ours for that message: derived
  from a changed From, it would overwrite the other account's draft. So the
  draft carries the From picked (`account`), which a restore picks again
  where it can. From alone makes no draft.
- **Back to a cached page** (`pageshow`, persisted) takes the stored draft as
  a load does, through the same function, since another page may have moved
  it on; until it is edited it also follows the stored draft, for the page
  it came back from may save its last keystrokes only then. One whose draft
  is gone leaves for the inbox. `pagehide` aborts the upload under way. The
  pages are `no-store`, which Chromium 159 doesn't cache; that is the
  browser's choice, not a rule.
- **A change to the files that the browser's storage didn't keep** says so,
  or a restore would be missing the file, or have back the one removed,
  without a word. Any save can find it, the typing's included, since an
  image comes and goes with the text; each change is said once (`noteSave`).
- **Discard always posts**, whether or not the draft names a file now: one
  removed left its bytes. It is sent `keepalive`, and the sweep has the rest.
- **The HTML-only quote** is saved when it lands on a draft something else
  already made one: a file attached first would have stored the draft
  without it, and a restored draft isn't quoted again.

Which test holds what:

| Rule | Test |
|---|---|
| A hash without files is the earlier build's (a literal) | `TestHashWithoutFiles` |
| A file missing or damaged: `rejected`, gmi never started, the manifest handed back, the same draft sendable after | `TestSendFileProblems` |
| Too big, rendered or before base64 | `TestSendTooBig` |
| A repeat answered with the directory gone; the outbox kept on unknown, busy and rejected, dropped once Gmail has it | `TestSendOutcomesAndOutbox` |
| `mixed` around what the message was; names (as notmuch reads them too), base64, types | `TestSendFiles` |
| A failed send's re-render keeps the draft's key | `TestSendKeepsDraftKey` |
| Only 32 and 64 lowercase hex reach the filesystem | `TestOutboxPaths` |
| No name or path in a log | `TestOutboxLogsNoName` |
| An upload past its draft's discard; the sweep and what counts as use | `TestOutboxUploadAfterDiscard`, `TestOutboxSweep` |
| The manifest's strictness; names and types their own answer | `TestParseManifest`, `TestFileNameAndType` |
| The page's two limits are the server's | `TestOutboxPageLimits` |
| Loopback and peer, never the phone; the upload's `Wait` | `TestListenerRoutes`, `TestRouteTable` |
| Over the link, and an SVG or a page refused as a thumbnail | `TestOutboxEndToEnd`, `TestHostileUpstream` |
| What blocks a send, what a page takes from the stored draft, the totals, the marker dropped on discard | `web/compose.test.js` |
| In Chromium: attach and restore, Back to a cached page, From changed and the send failed, a lost answer with the files gone, storage that refuses | `TestComposeBrowser` |

`TestComposeBrowser` runs wherever Chromium and node are installed, on
`TestShellWorkerBrowser`'s driver, and takes `no-store` off the pages so that
they are cached. Retry, focus and discard have no test: they were driven once
in Chromium on the fixture mail.

## As built: piece 2

`markerName` and `placedFiles` in `outbox.go`, the layers in `compose.go`
(`writeRelated`, `quoteHTML`), and in `compose.js` the pure half's "images in
the text" and the page's `edit` and `takeIn`. What departs from the contract,
or isn't plain from it:

- **Trimmed** is of spaces and tabs only: the two languages' own trims differ.
  Quoted is `>` in the first column, which is `plainLines`' depth.
- **The caret ends on the line after the marker**, not on the marker's: the
  next letter typed there would unmake it. Where that line is a quote or its
  attribution, or another marker, which typing would spoil the same way, the
  caret gets an empty one. Another marker's line isn't split either.
- **After a chip's remove** the caret is where the marker was, or at the end of
  the line above when a marker or a quote is now under it; with a letter unsafe
  in both, the focus goes to the next chip instead (`caretAfter`).
- **A selection isn't replaced**: the marker goes at its end.
- **The caret is the one at the drop or paste**, though the file's first bytes
  are read after it, unless the body has changed by then: then it is the
  caret as it is. Leaving the page, taking a stored draft and a discard each
  void a read under way.
- **The quote goes in by `insertHTML` when it is long** (50 lines), its text
  escaped so that no tag can be in it. `insertText` types line by line, each
  slower than the last: 4,000 lines took over 40s in Chromium 159, against
  0.4s. A marker's removal that spans that much text does the same.
  `setSelectionRange` before either ends the undo step the last typing is in.
  An edit the browser refuses falls back to `.value`.
- **A newline that ends both the text replaced and its replacement is left out
  of the edit** (`trimEdit`). Chromium 159 redoes a replacement that reaches
  the end of the body without the text: with the same marker above and below
  a paragraph, the chip's remove, undone and redone, took the paragraph too.
- **Under a modal dialog the body can't take the focus**, so an edit there
  would be `.value`'s. The late quote, and an image read by then, wait for the
  dialog to close; a drop does nothing, as during a send.
- **A page back from the cache keeps its unplaced images only while the stored
  draft has its id and its text** (`takeFiles`), where the contract has none:
  `.value` doesn't empty Chromium's undo stack, and an undo after it can still
  bring a marker back. With any other draft it has exactly the stored
  manifest, for a marker typed on another page is text, and an undo back past
  it finds its image gone.
- **An upload whose marker is gone** goes on, unless another file waits for
  it: then it gives way, and starts again if an undo brings it back.
- **Several images dropped together** are one edit, so one undo.
- **A send while a dropped image's first bytes are still being read** is
  refused, as it is while one uploads.
- **Two inline entries of one name** are refused with the manifest: the marker
  couldn't say which. Bytes that aren't the inline type named read as missing.
- **The mark while dragging** goes by the type the browser gives, since the
  bytes can't be read until the drop: a mislabelled file may land as the other.

Which test holds what:

| Rule | Test |
|---|---|
| In the text or not, and the names, the same in both languages (`testdata/compose/inline.json`) | `TestInlineCases`, `web/compose.test.js` |
| Only attached files: the hash and the MIME of the build before (literals) | `TestAttachedAsBefore`, `TestHashWithoutFiles` |
| An unplaced image is not hashed or sent | `TestHashWithoutUnplaced`, `TestSendInlineAlone` |
| The layers, each image once, the Content-IDs, widths, names and alt, read by notmuch and Go | `TestSendInline` |
| The bytes are the type when they go; the manifest's `inline` | `TestSendInlineNoImage`, `TestParseManifest` |
| A repeat with an image in the text, its outbox gone, for each outcome | `TestSendOutcomesAndOutbox` |
| Where a marker goes, what its removal takes, the sniff, what a page back from the cache keeps, which failed save is said | `web/compose.test.js` |
| In Chromium: drop on the body and elsewhere, a text drop, a folder, paste, the focus kept, a marker gone mid-upload, Back, a read that lands late, a drop during a send or under a dialog, storage that refuses, an upload answered as another file, a failed send's re-render, the late quote short and long | `TestComposeBrowser` |
| Each edit, undone and redone twice, gives back the exact text: the marker first, last and between, short and over 50 lines | `TestComposeBrowser` |

Its undo and redo are the browser's own, by key events. Most of its drags are
synthetic; "files from the disk" is a DevTools one. That an untaken drop
would open the file isn't shown there: the checks are that each drag event is
taken.
