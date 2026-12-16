# Files in the composer

Design, settled 2026-12-15; nothing here is built. A message pneu sends can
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
- Insert with `document.execCommand('insertText')`: `setRangeText` and
  `.value` empty the textarea's undo history. In a quoted line the marker
  goes on a new line of its own.
- Inline types are PNG, JPEG, GIF and WebP, judged by the server from the
  bytes. Anything else, SVG and HEIC included, is attached.
- `<img>` gets a `width` (the image's own, capped) where Go can read the
  dimensions; Outlook ignores `max-width`, and a screenshot from a scaled
  display would fill the reader's window.

Declined: a `contenteditable` body showing the picture in place. It needs a
sanitizer on the way out and puts HTML in the draft, the re-render and the
send hash (PLAN.md, "Reply and compose, plain text").

## Where the bytes live

A file uploads when it is picked, not when the message is sent. localStorage
can't hold it, a file input is empty again after a failed send's re-render,
and on a client the slow upload stays out of the one request that must never
repeat.

- `$XDG_STATE_HOME/pneu/outbox/<draft id>/<sha256>`, directories 0700, files
  0600, written whole (temp, fsync, rename). The draft id is the form's
  `message_id`, its hex part alone as the directory's name.
- The draft in localStorage, and the form, carry `{id: sha256, name, type,
  size, inline}` for each file. `FIELDS` is strings only: the files are a
  field of their own, and `sameFields` must see them, or a draft holding only
  a file is dropped as empty.
- Removed on discard and on an accepted send, and swept 30 days after its
  last use, the send log's clock (`SendKeep`). A draft whose id is replaced
  at that age has lost its files too; its chips say so.
- Routes, loopback and peer, never `Phone`: upload (raw body, name in the
  query, since the client strips `Pneu-*` headers), remove, and a preview
  serving raster types only, to an image fetch only, as `/img` does. Upload
  needs a `Wait` of minutes: the client's timer covers the body going up.
- A file's name is the sender's own, but still a name: base name only, no
  control characters, RFC 2231 when it isn't ASCII, and never logged.

## Sending

- `multipart/mixed` (the attachments) holding `multipart/related` (the inline
  images) holding `multipart/alternative`, less any layer with nothing to do.
- `outgoing.hash` covers each file's hash, name, type and placement, appended
  only when there are files: a record written by an earlier build must still
  match its draft.
- The hash comes from the form's sha256s, so a repeat is answered from the
  send log after the files are gone. The bytes are opened, and checked
  against their sha256, only for a fresh reservation; one that is missing or
  wrong records `rejected` and the page names it.
- Submitting while a file uploads is refused with a message, not queued.

## Size

The whole message is at most 25,000,000 bytes as MIME, about 18 MB of files.
pneu enforces it, at upload and again before the reservation. Gmail's refusal
would come after lieer's "sending message" line, which is `unknown`: the page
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

1. The outbox, its routes, the MIME, the paperclip and chips.
2. Markers, drop and paste.

Forwarding stays out (PLAN.md), though a forward's attachments could be
copied into the outbox.
