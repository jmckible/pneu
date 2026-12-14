# Trackers and the image fetcher: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/imgproxy`,
`internal/imgstore`, `web/static/trackers.js`, the `/img` routes and the
frame's image map (mailframe.js `mapImages`, `cspFor`; app.js and
viewer.js's asks).
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- `internal/imgproxy` is the only code that fetches a URL a message names
  (docs/trackers.md "4a. The fetcher"). Prefetch and the `/img` POST go
  through its `Fetch`; nothing else gains a fetch of mail's URLs.
- The contract holds on every hop, before DNS: `https`, `unsub.WebURLOK`
  (no userinfo, no IP literal in any spelling), port absent or 443, at most
  2,048 bytes as given and as Go writes it, and not a `drop` host or a
  redirector of trackers.js. Then every A answer is `unsub.PublicIPv4` (no
  IPv6), the first is dialled, pinned, and `controlPublic` checks the
  socket's address again. Redirects are followed by hand, three at most,
  each target held to the whole contract with a fresh resolve. A GET with
  one constant User-Agent and `Accept`; no cookie, Referer or compression.
- Each hop owns its connection, as webpush's sends do: the fetcher dials
  and runs the handshake (ALPN `http/1.1` only) under the fetch's context
  and deadline, and a transport made for that one request gets it once
  (`DialTLSContext`, `req.Close`). It reads nothing before the first write
  (Go logs, quoted, bytes that come before a request) and ignores the
  transport's deadlines. The fetcher closes the raw socket when the hop is
  over, before it releases the host slot: never let a transport dial for a
  hop, or drain one (Go drains up to 256 KiB of an unread body).
- No config, environment variable or exported knob moves an address, adds
  a host or loosens the contract; `Limits` sets only the hourly ceilings.
  Tests replace resolve, dial, the address policy, TLS roots and the clock
  through the `Fetcher`'s unexported fields, and never reach a real host:
  TLS servers on loopback only. `controlPublic` is tested directly.
- A URL, a host and a Go error are mail content: none reaches a log, a page
  or status.json. The package logs nothing; a fetch returns the image or a
  category constant, and no exported function returns an error that could
  carry a URL (`*url.Error` does). Keep it so when wiring it in.
- What is kept is the bytes as they came and our type for them (PNG, JPEG,
  GIF or WebP, sniffed, the header agreeing), never the remote's header and
  never SVG. They are bytes whose first bytes sniff so, not a validated
  image (`GIF89a` and then anything passes): whatever serves them keeps
  our type, `nosniff` and the image-destination check, and nothing else
  treats them as safe.
- Budgets are spent per hop and on failure. A hop is admitted atomically
  once its slots are held, just before DNS, so a wait spends nothing; past
  a ceiling a fetch, or a redirect before it waits for its next host,
  returns `budget` at once, and only a slot is waited for. No byte is
  read without a reservation, and a refund goes to the hourly window that
  lent it. With no declared length, a body that takes a byte budget's
  last byte is `budget`, whether or not it ended there. The byte budgets
  count the decoded response body: headers (16 KiB at most an answer)
  and chunk framing are not counted.
- Declared trailers are `protocol` on any answer, a redirect included,
  before its status is looked at. An undeclared one is seen only on a
  body that is read, so never on a redirect's.
- The table is trackers.js, the one file: Go reads its bytes
  (`ParseTable`), never a copy. `ParseTable` and mailframe.js's
  `checkTrackers` accept the same tables and give the same answer for
  every ASCII host name, all either caller passes (Go's matches no other);
  testdata/trackers/vectors.json holds them together, read by
  `TestVectors` and web/trackers.test.js. A change to either matcher or
  validator changes both and gains a vector.
- Both validators check `strip` and `unwrap` alike (Go uses neither):
  a change to an entry's shape changes `checkTrackers` and `ParseTable`
  together, with `good` and `bad` vectors.
- `internal/imgstore` fetches nothing itself: every fetch is its
  `Fetcher`'s, under the server's context (it ends when shutdown begins),
  never a request's. It logs only
  a fixed line with the account's name; never a URL, a host or an error.
  Tests give it a fake fetcher and temp directories, never the real ones.
- The index is committed `dirty` with the batch's fetches reserved before
  a batch starts (those not yet admitted: an admitted one is in the
  budget already; the bytes of every one in flight at the most a fetch
  reads), and a file is renamed into place before an index names
  it. Only a number a committed index names is ever served or answered,
  and only through the generation's `os.Root`, at the index's size. An
  index that is there and couldn't be read is replaced as a unit: its
  directory renamed aside and removed, an empty one made, never a file
  written beside what an old index may name.
- Production writes no ledger line and no start until 4d; only tests call
  `SetStart` and `Record`. A start that can't be read is `pending`, never
  `legacy`.
- `GET /img` refuses any `Sec-Fetch-Dest` but one `image` before it opens
  anything, and `DestImage` in `Checker.Check` holds every answer below
  400 to a whole 200 raster under `part-sandbox` to an image destination,
  and every error to `text/plain` under `data`.
  Neither `/img` route has `Phone: true`, and the phone's `/body` sends
  none of `gen`, `state`, `images`, `failed` until 4d.
- `POST /img` takes a URL only if it occurs whole in the frame's own
  content (the body's `html`, or an `analyze` attachment `partView`
  renders as `html` or `markdown`, never the body's part), as written or
  entities decoded once. Nothing else widens what a caller may ask for.
- The frame classifies and drops on the URLs as the message wrote them,
  and only then maps (`mapImages`, `postProcess`'s last pass). What it
  maps never goes back through classification or into `ctx.parts`, and a
  `/img/` path a message writes is a same-origin URL, dropped as one: a
  message never names the cache.
- A URL maps only as an own property of `opts.images`, only an https URL
  as written of at most 2,048 bytes, and only to `imgBase` followed by a
  canonical decimal; anything else stays remote, which the policy
  refuses. `unmapped`, what the page may ask for, is the rest of those,
  distinct, in document order, 100 at most, and only where the URL would
  load as an image: `imageAttr`'s attributes, an `<img>`'s first remote
  srcset candidate beside a src that isn't remote, CSS `url()` and
  image-set candidates the filter kept (comments aside, never
  `@font-face`); never a CSS string that is text (`content`'s), a
  `<source>`'s, a `<div src>` or anything on the phone.
- `cspFor` names this frame's image base, this message's part prefix and
  `data:`: never a scheme source or a host, and a prefix that doesn't
  validate (`imgBaseFor`, `partBaseFor`) names nothing, on the desk too.
  A path source is no segment boundary in either engine (Chromium
  compares the whole path decoded, as a prefix: hostile 76), so the
  routes under `/img/` and `/part/` are the wall for what it admits:
  `GET /img` serves only its canonical path, and neither may redirect.
- The page asks by itself only for `legacy` and `evicted`, never where it
  was rendered held, with `auto`; a click asks with `retry`; an
  attachment's frame only on a click. A `/body` without `gen` (the phone,
  no store) means no image base, no ask and no control.
- Link cleaning is mailframe.js's `cleanLink` and nothing else's, in the
  fixed order: unwrap (at most twice), strip, recheck with the consumer's
  own `ok`. A value is decoded once, never twice. Strip works on the
  query's text, never through `URLSearchParams` or any re-serialisation,
  and never reads the fragment. Any failure, a second-level one included,
  leaves the link exactly as written. The frame cleans with `LINK_OK` and
  `appLink`; `declaredAction` compares what the message wrote and cleans
  only the winner, with `ldURL`. Plain-text bodies are not cleaned.
