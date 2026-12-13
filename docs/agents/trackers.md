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
  2,048 bytes, and not a `drop` host or a redirector of trackers.js. Then
  every A answer is `unsub.PublicIPv4` (no IPv6 at all), the first is dialled,
  pinned, on a transport made for that hop alone, and the dialer's
  `Control` (`controlPublic`) checks the socket's address again. A redirect
  is followed by hand, three at most, and its target meets the whole
  contract again with a fresh resolve. The request is a GET with one
  constant User-Agent and `Accept`: no cookie, Referer, Accept-Language or
  compression.
- No config, environment variable or exported knob moves an address, adds
  a host or loosens the contract; `Limits` sets only the hourly ceilings.
  Tests replace resolve, dial, the address policy, TLS roots and the clock
  through the `Fetcher`'s unexported fields, and never reach a real host:
  httptest TLS servers on loopback only. `controlPublic` is tested directly.
- A URL, a host and a Go error are mail content: none reaches a log, a page
  or status.json. The package logs nothing; a fetch returns the image or a
  category constant, and no exported function returns an error that could
  carry a URL (`*url.Error` does). Keep it so when wiring it in.
- What is kept is the bytes as they came and our type for them (PNG, JPEG,
  GIF or WebP, sniffed, the header agreeing), never the remote's header and
  never SVG.
- Budgets are spent per hop and on failure, and past a ceiling a fetch
  returns `budget` at once; nothing queues but the wait for a slot, which
  the caller's context bounds.
- The table is trackers.js, the one file: Go reads its bytes
  (`ParseTable`), never a copy. `ParseTable` and mailframe.js's
  `checkTrackers` accept the same tables and give the same answer for
  every host; testdata/trackers/vectors.json holds them together, read by
  `TestVectors` and web/trackers.test.js. A change to either matcher or
  validator changes both and gains a vector.
