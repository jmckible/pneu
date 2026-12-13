# Web Push: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for `internal/webpush` and anything that sends through it.
Read it whole before the first edit there. Its rules bind as AGENTS.md's do.

- The Web Push boundary is `internal/webpush` alone (docs/phone.md "As
  built: step 4"; nothing wires it in yet): nothing else POSTs to a push
  service. A subscription comes from a page, so only `ParseSubscription`
  makes one, refused never cleaned: exactly `https://`, a host on the
  constant list (`web.push.apple.com`), a path of unreserved characters,
  no userinfo, port, query, fragment or percent-encoding, 2,048 bytes;
  `p256dh` a P-256 point, `auth` 16 bytes, canonical unpadded base64url.
  The request is built from the host constant and that path. The dialer
  refuses the whole dial if any resolved address isn't public (loopback,
  private, link-local, multicast, the tailnet's `100.64.0.0/10`, special-
  purpose blocks, IPv6 outside `2000::/3` and the prefixes that embed
  IPv4), connects only to the addresses it checked, on 443, and its
  `Control` checks again. No config, environment or hook adds a host or
  moves an address; tests reach `internal/webpush/webpushtest` only
  through `internal/webpush/internal/testhook` (resolver, the connect
  after the check, TLS roots, the elapsed-time clock), never a real push
  service. Each `Send` owns its connection: it dials and runs the TLS
  handshake itself inside its deadline, sets that deadline on the
  socket, hands the connection to a transport made for that one request
  (`DialTLSContext` yields it once; no other dial), and closes the
  socket, without close_notify, before the answer's body and whatever
  happened. Never let a transport dial for a send: Go detaches its dial
  from the request's cancellation and pools what it gets. The
  connection reads nothing before the first write (HTTP/1 logs, quoted,
  bytes that arrive before it counts a request) and ignores the
  transport's deadline calls. The handshake offers h2 only when the
  transport has HTTP/2 (not under `GODEBUG=http2client=0`). A 201
  counts only once the body is all out within the deadline (HTTP/2:
  `WroteRequest` without an error, which Go fires after the DATA
  flush; HTTP/1: the connection's writes ending in the body, because
  its `WroteRequest` comes before the last flush), else `network`. The
  timeout and the TTL budget start at `Send`'s entry. The transport's
  `RoundTrip` is called directly (never an `http.Client`, which parses
  and may follow `Location`): no redirects, no environment proxy, 10s to
  the status, the body never read, only 201 accepted. One `Send` puts
  the body on the wire at most once: `GetBody` refuses once
  `httptrace.WroteHeaders` has fired, and there is no second connection,
  so Go never replays the POST. Failures are `*webpush.Error{Op, Code,
  After}`, a closed vocabulary and a `Retry-After` (every digit read,
  saturating) clamped to what is left of the message's TTL on the
  monotonic clock; nothing a push service wrote reaches a log, a page or
  status.json.
  `GODEBUG=http2debug` makes Go's HTTP/2 client print `:path` and
  `authorization`, the one known way a capability reaches a log: an
  operator's own act, never on a server with phones. `Send` sends once:
  retries, and the 401/403 retry, are the caller's. Every body is one
  size (`BodySize`); a payload over `MaxPayload` is refused, not cut.
  VAPID: `phone/vapid.pem` (the peer key's rules: dir exactly 0700, file
  0600, opened `O_NOFOLLOW|O_NONBLOCK` and checked regular before a read,
  4 KiB, one PKCS #8 P-256 block whose DER is exactly what `MarshalPEM`
  writes), written once by link and never replaced; stale `.vapid-`
  temp files are removed at every load, by names read from the checked
  directory and matched literally (never a glob, which reads the
  directory's own name as a pattern), regular files of ours alone,
  cleanup and creation under an flock on `phone/vapid.lock` (never
  replaced). The directory is opened once as an `os.Root` (the
  directory `Lstat` saw, 0700, ours) and the whole transaction is
  relative to it, so swapping the path changes nothing; each named file
  is `Lstat`ed before and after its open (a Root follows an in-root
  symlink). Tokens: ES256 as raw `R || S`, `aud` the endpoint's origin,
  `exp` 12 hours (at most 24), `sub` the configured contact (https with
  a host name, or `mailto:` one address judged as its escapes decode: no
  control, space or non-ASCII byte), and the body's key id never the
  VAPID key; the zero `Key` gives empty strings and errors, never a
  panic. `Topic` is opaque (an HMAC under a key derived from the VAPID
  key). The VAPID key, a subscription's keys and its endpoint (a
  capability) are never logged, printed or put in an error: `Key` and
  `Subscription` implement `fmt.Formatter` on the value and keep their
  parts behind an unexported pointer to a pointer (held in another
  type's unexported field, fmt prints them by reflection, and under `%s`
  it prints a pointer to a struct as the struct), so every verb and
  `encoding/json` see nothing; the fake's types redact for every verb
  and JSON. RFC 8291's example is pinned byte for byte
  (`TestRFC8291Example`), and the fake's own checks are tested against
  hand-built requests.
