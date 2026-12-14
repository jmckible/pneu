# Trackers and the image fetcher: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/imgproxy`,
`web/static/trackers.js` and, from docs/trackers.md step 4b, the `/img` routes.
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
- Link cleaning is mailframe.js's `cleanLink` and nothing else's, in the
  fixed order: unwrap (at most twice), strip, recheck with the consumer's
  own `ok`. A value is decoded once, never twice. Strip works on the
  query's text, never through `URLSearchParams` or any re-serialisation,
  and never reads the fragment. Any failure, a second-level one included,
  leaves the link exactly as written. The frame cleans with `LINK_OK` and
  `appLink`; `declaredAction` compares what the message wrote and cleans
  only the winner, with `ldURL`. Plain-text bodies are not cleaned.
