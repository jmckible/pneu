# The phone: a tailnet listener and Web Push

Design for PLAN.md "Attention and the phone", steps 3 and 4 of its order.
Verdicts, rules and the model (steps 1 and 2) are docs/attention.md.

Nothing here is built. Reviewed adversarially (Codex, 2026-12-11) before
any code; the numbered notes (P1…) point at that review's findings, and A9
at the plan's own review.

Two names to keep apart: **push sync** is the existing Gmail watch over
Pub/Sub (`internal/push`, `pneu push`, state under `push/`). What this
document adds is **Web Push**, notifications to a browser. Its code is
`internal/webpush`, its state is under `phone/`, its commands are
`pneu phone …`, and nothing of it is called "push" alone.

## What it is

The server's own pages, served to one paired phone's browser over the
tailnet, installed to the Home Screen, with a notification when a message
arrives at `now`. Server only; a client daemon never serves a phone.
Optional: nothing listens without `"phone": {"port": N}` in config.json,
and, like the peer listener, only with the control socket up.

Not the Gmail app reading labels, not a relay service, not a native app
(PLAN.md says why).

## The listener

A third listener, beside loopback and the peer link. It reuses the peer
listener's machinery and differs where a browser forces it to.

- **Bind:** this node's own tailnet addresses from tailscaled's LocalAPI,
  reconciled every 10s, never a wildcard: `peer.Server`'s reconcile loop,
  on the phone port. Everything closes when tailscaled isn't Running.
- **Refused before TLS.** There is no client certificate to pin, so whois
  runs at accept, on the TCP remote address, before a byte of handshake is
  answered: a connection from anything but a paired phone's node is closed.
  An unpaired node learns the port is open and nothing else.
- **TLS:** 1.3 only, no client certificate, no session tickets. The
  certificate is the node's `ts.net` one (below), and a handshake whose
  SNI isn't that name is refused (P8).
- **HTTP/2 and HTTP/1.1.** The peer listener is HTTP/2 only because its one
  client is pneu's own transport; a browser chooses.
- **Leases as on the peer link:** each connection holds a 60s whois lease,
  renewed by the 10s sweep whatever it carries, and is closed with all its
  streams when the lease lapses or whois refuses (`peer.CheckWhoIs`,
  unchanged: the node's own address, the paired StableID, untagged, not
  shared in, this node's user).
- **A lease bounds who, not how long a write may stall (P8).** Ordinary
  routes get a server write timeout. A stream (`/events`) sets a deadline
  on each write (`http.ResponseController`) and sends a comment every 30
  seconds, so a suspended phone's stream is closed within a minute instead
  of holding a goroutine for as long as the node stays paired.

### The certificate (P9)

iOS gives a service worker and push only to a secure origin with a trusted
certificate, so the listener serves this node's Let's Encrypt certificate
for `<machine>.<tailnet>.ts.net`, issued through tailscaled.

- **Consent first.** Every Let's Encrypt certificate is logged to
  Certificate Transparency, so issuing one publishes the machine's and the
  tailnet's names to anyone, forever. The daemon never asks for a
  certificate on its own: `pneu phone init` shows the exact name, says
  what publishing it means, and records a yes for that name in
  `phones.json`. A different name later (the machine was renamed) needs a
  new yes. The address behind the name is still reachable only from the
  tailnet.
- The name is `CertDomains` in LocalAPI status (a new field on
  `tailscale.Status`; present on this machine, one entry). An empty list
  doesn't say why: HTTPS certificates off for the tailnet, MagicDNS off,
  or tailscaled not yet up. The reason code is `no-cert-name`, and
  INSTALL.md lists the causes to check.
- The pair comes from `GET /localapi/v0/cert/<domain>?type=pair&
  min_validity=<duration>` (the path is in the installed 1.106.4 client
  binary). A new call on `internal/tailscale`: the fixed socket, the
  domain only ever the consented one, the answer capped (64 KiB) and
  parsed as PEM blocks.
- **Validated before use:** exactly one private key, which matches the
  leaf; the leaf's only DNS name is the domain; the chain parses; now is
  inside its validity. Anything else is `cert-invalid` and is not served.
- **Never in a handshake.** Issuing takes an ACME round trip. The listener
  serves from memory through `GetCertificate`; a background loop asks
  again daily and whenever the leaf has under 14 days left, with a
  two-minute deadline of its own (`CallTimeout`'s 2s is for whois), backing
  off after a failure from a minute to a day.
- **A failure contract, in closed reason codes** the account view shows:
  `no-cert-name`, `no-consent`, `cert-denied`, `cert-failed`,
  `cert-invalid`, `cert-expired`. A failed refresh keeps a still-valid
  pair. Expiry, the name leaving `CertDomains`, or a consent that no
  longer matches the name stops the listener and closes its connections.
- The private key is held in memory and never written by pneu. tailscaled
  keeps its own copy.
- tailscaled refuses the call ("cert access denied") unless the caller may
  fetch certificates. The rule as recalled is root or the node's operator
  (`tailscale set --operator=$USER`), which is set on the author's
  machine. Operator is a wider right than fetching one certificate, so
  INSTALL.md prescribes it only after the least privilege that works has
  been established on a machine without it.
- **No HSTS.** It applies to a host on every port, and would break any
  plain-HTTP service the user runs under the same machine name.

Could not verify here: the order of blocks in a `type=pair` answer
(recalled: key first), the exact permission rule, and whether a certificate
for this node already exists. Asking would issue one, so nothing was asked.

## Identity (P4)

Two things, each proving what the other can't.

- **whois says which device, for a lease.** WireGuard authenticated the
  packet's source, and tailscaled names the node: its StableID, owner,
  tags and sharer, all of which `CheckWhoIs` holds to the record. It is
  checked at accept and every 10 seconds after. A request is not a whois:
  `Identify` checks that the connection is registered, unrevoked, inside
  its lease, and that its record is the same one in the live generation
  of `phones.json`, so a removal or a re-pair refuses the next request,
  not the next sweep.
- **A cookie says which browser on it.** Every app on the phone, and every
  page in every browser on it, shares the node. `__Host-pneu-phone`:
  `Secure`, `HttpOnly`, `SameSite=Strict`, `Path=/`, 400 days. Its value is
  a 256-bit random token made at pairing; the server stores only its
  SHA-256, in the record. Checked in constant time on every request but
  the pairing routes.
- Neither alone is enough, and nothing else is consulted: no header names
  the phone.
- **A node that is replaced is a new node.** Re-registering a phone with
  Tailscale gives it a new StableID, the record no longer matches, and it
  pairs again. A phone restored from a backup that carries both its node
  identity and the app's cookie is the same phone as far as this design
  can tell: that is a cloned device, out of scope as a cloned laptop is
  for the link (docs/client.md, T7).
- whois as pneu reads it has no key expiry. An expired node key stops the
  node's packets, so the listener needs nothing more; a notification
  doesn't travel the tailnet, so sending has its own check (Revocation).

### What shares the name (P5)

A tailnet node has one `ts.net` name, and cookies ignore ports. Review
asked for a dedicated hostname; there isn't one to have without a second
node or a Tailscale service, which is more machinery than the risk
deserves. What is actually exposed, and what answers it:

- Any other HTTPS server on this machine's name (realistically a
  `tailscale serve` in front of something else, since only tailscaled
  holds the certificate) **receives** the cookie when the phone visits
  it. The token is useless except from the paired node, and that server
  is not the phone.
- A page from that server, open on the phone, is same-site with pneu, so
  `SameSite=Strict` lets its requests carry the cookie. So every request
  on the phone listener must also say `Sec-Fetch-Site: same-origin`, or
  `none` for a navigation the user started (the Home Screen launch). A
  cross-port request says `same-site` and is refused before any handler.
  Mutations need the exact Origin as well (Requests).
- That server can **overwrite** the cookie (`__Host-` stops a sibling
  host, not another port). The result is an unknown token, which is a
  refused session and a re-pair, never someone else's session: the server
  accepts only hashes of tokens it issued.
- INSTALL.md says so, and says not to serve anything untrusted on the
  machine's name.

### A navigation another app started

A strict cookie isn't sent on a navigation that began outside the site (a
link tapped in Messages, possibly a notification's own click). A paired
node without the cookie on a GET gets a static page with one link to the
path it asked for, validated as a local path. Tapping it is a same-site
navigation, which carries the cookie. Never an automatic redirect: the tap
is what keeps `Strict` meaning something.

## Pairing (P5)

Modelled on `peers.json`: only the CLI writes the file, the daemon
acknowledges. A code proves possession of the code and nothing about which
browser typed it: another app on the phone is the same node and can send
any Origin it likes. So pairing ends with the person at the terminal
confirming a number that only the browser being paired displays.

1. `pneu phone init`, once: the certificate consent above.
2. `pneu phone add <name>` on the server lists this node's candidates from
   LocalAPI status and whois: nodes of this user, untagged, not shared in.
   The user picks one. Its StableID is the record's node.
3. Under an flock on `phone/phones.lock` (never replaced), the command
   writes `phone/phones.json` (dir exactly 0700, file 0600, `O_NOFOLLOW`,
   temp + fsync + rename + fsync dir) with a new generation and hash: name,
   node, state `pairing`, a code's hash and its expiry. The daemon
   acknowledges `phones-reload <gen> <hash>` on the control socket. No
   daemon: pairing needs one, and the command says so.
4. It prints the URL and the code (eight characters, ten minutes) and
   waits.
5. On the phone, in Safari: open the URL, Add to Home Screen. The page a
   paired node sees without a cookie is the pairing page: static, its own
   policy class, no script.
6. **In the installed app,** enter the code. A Home Screen app may not
   share Safari's storage (verify on the device), so the cookie has to be
   set there. A right code makes an attempt: the daemon mints the session
   token and a six-digit number, keeps both in memory, and answers with a
   page showing the number and a Continue button.
7. The terminal asks for the number on the phone. The command sends
   `phone-confirm <name> <number>` and gets back the token's hash (64 hex,
   all the control socket carries), writes the record as `paired` with
   that hash under the lock, and waits for the daemon's acknowledgement of
   the new generation.
8. Continue, on the phone, now answers with `Set-Cookie`. Before step 7 is
   acknowledged it answers "confirm at the terminal".

- **Attempts are persisted before they are answered** (a daemon-owned
  `phone/pairing`, same file rules): five wrong codes, or three wrong
  numbers, end the pairing, and a restart doesn't reset the count. A code
  is consumed by its first right entry; a second entry is refused, so two
  browsers can't both hold an attempt.
- The pairing form's page is `phone-pair` with `Referrer-Policy:
  same-origin`, as compose's is: under `no-referrer` a form POST carries
  `Origin: null`, which the Origin check rightly refuses.
- A phishing page in the phone's browser can't use a code it was given:
  its POST carries its own Origin. An app that isn't a browser can lie
  about Origin, which is what the number is for: its attempt would show a
  different number from the one the user reads in their own app.

`pneu phone list | remove <name> | reset <name>`. On a client these run on
the server over SSH as the account verbs do (`internal/remote`), or refuse
with the SSH hint; decided when built.

## Revocation (A9, P6)

One act ends everything a phone holds. Enrollment, a subscription change,
a send and a removal are serialized by the record's generation: each reads
the generation it started under and does nothing once it has moved.

`pneu phone remove` writes the record out of `phones.json`, and the daemon
acknowledges the new generation and hash only once, in this order:

1. the record is out of the live generation, so whois-at-accept,
   `Identify`, the cookie (the same record) and every sender refuse it;
2. every connection from it is closed and its handlers have returned,
   `/events` included (the registry and `awaitFinished` the peer listener
   already has);
3. every send in flight for it has been cancelled and joined;
4. its subscription and anything queued for it are deleted.

- **What removal cannot recall:** a notification Apple has already
  accepted, and one already on the lock screen. The first is bounded by
  the message's TTL, an hour, where a push service would otherwise hold it
  for days. The second is the phone's own.
- A lease that lapses without a removal (the node was tagged, shared or
  re-owned) closes connections the same way.
- **Before every send,** since a subscription outlives its connection:
  LocalAPI status must show the record's StableID with an address, and a
  whois of that address must pass `CheckWhoIs`. Status as pneu reads it
  has no owner, tags or sharer, which is why whois is asked. Key expiry is
  read from status too (ipnstate carries it, recalled; confirm against
  the installed client's JSON) and an expired node gets nothing. Any
  doubt, tailscaled not answering included, is no send.
- A 404 or 410 from the push service deletes the subscription only if it
  is still the one the send used.

`pneu phone reset <name>` arms `Clear-Site-Data` for that phone's next
navigation, as `reset-window` does for the desk (`Auth.ArmClearSite`, the
only place the header is set), which also unregisters its worker.

## Requests (P8)

- **A route is on the phone only if it says so.** A new `Phone` flag,
  affirmative: a route added tomorrow without it does not exist on the
  phone listener. `PhoneOnly` marks a route that exists nowhere else
  (`/phone/pair`, the manifest, the worker script, the subscribe,
  unsubscribe and test routes). The peer listener and `ClientRoutes` leave
  `PhoneOnly` out, so a client daemon answers them 404. Routes a peer can
  see don't change, so the link protocol number doesn't. Tests enumerate
  the table three ways: what loopback serves, what a peer serves, what a
  phone serves, each pinned.
- Not `Phone`: `/open` (its nonce launch is the desk's) and the reauth
  routes (their consent ends at the server's own port 8080).
- **Host** is exactly the certificate's name and the phone port. **Origin**
  on anything but GET and HEAD is exactly the listener's origin as a
  browser serializes it: `https://<name>:<port>`, and with no port when
  the port is 443. Mutations are POST. `Sec-Fetch-Site` as above.
- A rebinding name can't complete TLS: the certificate is for the `ts.net`
  name alone, and the SNI check refuses anything else before a request
  exists.
- **The origin pages run in is the listener's own,** never a header:
  `Server.origin(r)` gains the phone case beside the peer one, and it is
  what templates, `Page.Origin`, the redirect check (`Checker.Origin`) and
  the mail frame's part base use. Every route keeps its cache class.
- **Policy classes:** `phone-app` and `phone-compose` are `app` and
  `compose` with `worker-src` naming the one worker URL in place of
  `'none'`. The phone listener's policy writer maps a route's class to its
  phone twin at the final header write, and `Checker.Check` knows the
  mapping. `phone-pair` is the pairing page (`default-src 'none'`, its own
  stylesheet, `form-action 'self'`). `phone-worker` is the worker script's
  (below). `data` is unchanged. There is no `part-pdf` on the phone.
- **`/theme.css`** is served as the server's own. `/events` is the server's
  hub directly, no re-encoding: the phone is not behind a client daemon.
- Logs name phones and nodes, never tokens, codes, numbers or endpoints.

### Why not `tailscale serve`

It would proxy HTTPS to loopback and say who called in a header. That
makes identity a header on a loopback request, and localhost is not a
boundary: any local process could send the header. It also moves the lease,
the per-request check and revocation's "connections are closed" into a
proxy pneu can't observe. The peer listener was built natively for the same
reasons.

## Mail on an HTTPS origin (P3)

The desk's mail frame is safe partly by accident of scheme. Its policy is
`img-src <origin>/part/… data:` plus `https:` when remote images load, and
it never allows `http:` because the app origin, loopback and the LAN are
plain HTTP. On the phone the app origin *is* HTTPS, so `https:` would let a
message make the browser fetch any path of pneu itself, and any other
service on the machine's name, with the session cookie attached. The URL
filter checks only the first URL, so a redirect reaches the same places.

- **On the phone a mail frame loads this message's parts and `data:`, and
  nothing else.** No remote images, and no click-to-load, which would need
  the same `https:`. The frame's policy is built from the listener's
  origin, and a test holds that the phone's never contains a scheme
  source.
- Remote images come to the phone with the image proxy (PLAN.md, Later),
  which fetches server-side and narrows `img-src` to the app origin
  everywhere. Not before.
- **`/part` on the phone is never active and never framed:** a PDF is an
  attachment under `part-sandbox`, not the desk's one unsandboxed frame;
  the same holds for a range request and for a direct navigation to the
  part's URL, which tests ask for by name.
- **A second engine.** Every rendering decision so far was made for
  Chromium: the frame sandbox, the meta CSP, DOMPurify's output,
  cross-document view transitions. iOS is WebKit. Before the listener
  serves a mail body, the hostile corpus is re-run in WebKit, with cases
  added for an image redirect to the app origin, CSS `url()` to it, and
  HTML and Markdown attachments.

## The page on a phone

- **Layout:** the portrait stack exists. One pane at a time on a phone.
- **What must gain a visible control.** The thread page already repeats its
  actions in a strip. A list has none: archive, trash, star, unread and the
  attention correction need a control on the row (a press-and-hold sheet,
  not swipes, which fight the scroll and the browser's back gesture), and
  undo needs its toast tappable. The tube needs a way to open it. Sync
  details, search and compose need an entry that isn't a key. Selection
  (`x`) is not carried over.
- **Coming back (P8).** iOS suspends a backgrounded web app and its stream
  dies. On `pageshow` and `visibilitychange` the page closes any stream it
  holds, opens one, and waits for that stream's `hello` before it refreshes
  anything or asks for a sync: one stream, reconciled from `hello`, never a
  refresh racing a reconnect.
- **Tailscale off** shows the browser's own failure, sooner or later: a
  cached name can still resolve and then time out. An offline page would
  need a `fetch` handler, so there isn't one.

## The service worker (P2)

The rule on `pneu.localhost` and on the peer link doesn't change: no
service worker, `worker-src 'none'`, and a client daemon answers any
`Service-Worker` request 404. Its reason (docs/client.md, R4) is that
script in the origin could register a worker that outlives the page and
the fix.

The phone origin gets exactly one. Review's point stands: an empty scope
alone doesn't answer R4, because a worker is script in the origin whatever
it controls. So the answer is in four places, not one.

- **Only one script can become a worker.** `/phone/push/worker.js`, a
  `PhoneOnly` route, is the only path that answers a request carrying
  `Service-Worker: script`; every other path refuses it.
  `Service-Worker-Allowed` is never sent, `worker-src` names that URL
  alone, and nothing else on the origin is served as JavaScript that a
  message could have written (`/part` never serves an active type).
- **The script's own response policy** (`phone-worker`): `default-src
  'none'`. A worker is governed by the policy its script arrived with, so
  this one cannot `fetch`, `importScripts` or open a connection, whatever
  its code says. Verify WebKit applies it.
- **Scope `/phone/push/`,** as wide as the script's path allows, holding no
  page and no route. If iOS won't deliver to a registration that controls
  no page, this design goes back to review. There is no root-scope
  fallback.
- **The script:** `push`, `notificationclick`, and `pushsubscriptionchange`
  if WebKit fires it. Never `fetch`. A test reads the shipped script and
  fails on a `fetch` listener, `importScripts` or any network call.
  - `push` shows one notification from the decrypted payload, bounded, as
    plain text. Every push shows one.
  - `notificationclick` opens only a path that matches the thread route
    exactly (`/t/<account>/<thread>`, the account by `ValidName`) or `/`,
    on its own origin. Anything else opens `/`.
- **The tripwire stays, scoped.** The desk's page unregisters every worker
  it finds (app.js). A phone page carries the one allowed script URL and
  scope from the server; it unregisters any registration that isn't
  exactly that, and says so in the sync line. On the desk, where the page
  carries none, everything is still unregistered.
- **Updates:** the page calls `registration.update()` each time it opens;
  the script is `no-store`; a changed byte installs at once
  (`skipWaiting`), there being no page to wait for.
- **Getting rid of it,** each tested on the device: "Turn notifications
  off" in the app unsubscribes, unregisters and tells the server;
  `pneu phone reset` clears the site's storage from the server's side;
  deleting the Home Screen app is the last resort.

AGENTS.md's line becomes: no service worker on the desk or the link; on the
phone origin this one, with these properties.

## Web Push

RFC 8030 (delivery), 8291 (payload encryption), 8292 (VAPID), written on
the stdlib: `crypto/ecdh` and `crypto/ecdsa` on P-256, `crypto/hkdf`,
AES-128-GCM. No dependency. Campfire does the same job with a gem.

### State

`$XDG_STATE_HOME/pneu/phone/`, with `phones.json`'s file rules.

- `vapid.pem`: the server's P-256 signing key, made by the daemon at first
  need. It signs VAPID tokens and does nothing else: the key agreement
  below uses a fresh key every send.
- `subs.json`: per phone, the active subscription and at most one pending
  one (endpoint, `p256dh`, `auth`, a version, the VAPID key's fingerprint
  it was made under), written only by the daemon under its mutex. A
  subscription made under another VAPID key is dead.
- `buzzed`: the ledger of what has been sent (below).

### Accepting a subscription (P1)

It arrives from the browser, so every part is the server's to check:

- endpoint: `https`, no userinfo, no port (or 443), no query oddities
  beyond what the service issues, at most 2,048 bytes, host exactly on a
  fixed list. The list starts as Apple's alone (`web.push.apple.com`,
  recalled, not verified): the first real subscription settles it on the
  device, logging the host and nothing else;
- `p256dh`: 65 bytes, a point on P-256 (`ecdh.P256().NewPublicKey`);
- `auth`: 16 bytes.

Anything else is refused, never cleaned.

**A valid subscription is not yet the user's phone.** Script in the origin,
or anything holding the session, could hand the server a genuine
subscription that belongs to someone else's device, and every later
subject would be encrypted to them. So a new or changed subscription is
only *pending*:

1. The server sends it one notification: "pneu" and a six-digit number,
   no mail in it.
2. `pneu phone confirm <name>` at the server's terminal asks for the
   number. Only a device that received the notification can show it.
3. Confirmed, it becomes the active subscription and the old one is
   deleted. Until then the old one stays active and mail goes there.
   Three wrong numbers or ten minutes discard the pending one.

Notifications still carry sender and subject: one that says only "new
mail" is what this is replacing. The page re-sends its current
subscription every time it opens; the same one is a no-op, and one the
platform rotated goes through the same confirmation, which the account
view and the next digest say is waiting.

### The wire (P10)

Payload encryption, RFC 8291 over RFC 8188's `aes128gcm`:

1. A fresh P-256 key pair `as` and a fresh 16-byte salt for every send.
2. `ecdh_secret = ECDH(as_private, ua_public)`.
3. `PRK_key = HKDF-Extract(salt = auth_secret, IKM = ecdh_secret)`;
   `IKM = HKDF-Expand(PRK_key, "WebPush: info" || 0x00 || ua_public ||
   as_public, 32)`, both keys as 65-byte uncompressed points.
4. `PRK = HKDF-Extract(salt, IKM)`;
   `CEK = HKDF-Expand(PRK, "Content-Encoding: aes128gcm" || 0x00, 16)`;
   `NONCE = HKDF-Expand(PRK, "Content-Encoding: nonce" || 0x00, 12)`.
5. One record: plaintext, the delimiter `0x02`, then zero padding, sealed
   with AES-128-GCM.
6. The body is the header `salt (16) || rs (4, big-endian) || idlen (1) ||
   as_public (65)` followed by the record. A service may refuse more than
   4,096 bytes, which leaves 3,993 for plaintext and padding; pneu's
   payload is far under and is padded to one fixed size.

VAPID, RFC 8292: `Authorization: vapid t=<JWT>, k=<public key>`. The JWT
is ES256 with the signature as raw `R || S` (64 bytes, not ASN.1), `aud`
the endpoint's origin, `exp` twelve hours out and never more than 24, and
`sub`, a contact URI the push service may require. `sub` is config, not
derived, and never the user's mail address by default (decision below).

### Sending (P11)

- One `http.Client`: no redirects, no environment proxy, ten seconds, the
  answer's body never read. Its dialer refuses any resolved address that
  isn't public (loopback, private, link-local, the tailnet's own range),
  so a wrong answer from a resolver can't turn an approved host into a
  request to the LAN.
- Only the status counts. 201 is **accepted**, which is all the ledger
  ever says: the protocol proves no delivery. 404 or 410 deletes that
  subscription version. 401 or 403 mints a new VAPID token and tries once
  more before marking notifications broken until the phone subscribes
  again; 400 marks them broken. 413 is a bug and drops the message. 429
  and 5xx retry, honouring `Retry-After` within bounds, until the
  message's TTL.
- A retry after a timeout may deliver twice. The notification's `tag` is
  the same for both, so the second replaces the first on the device
  without a second buzz.
- Failures are `*webpush.Error{Op, Code}` in a closed vocabulary, as
  `internal/google`'s are. Nothing the push service wrote reaches a log, a
  page or status.json.
- **What Apple learns:** the endpoint, this server's address, when and how
  often, the urgency and the topic. Padding hides only the length. So the
  `Topic` is opaque: an HMAC of account and thread under a key of the
  server's own, cut to the header's 32 characters. Nothing about the mail
  is in a header.
- `Urgency: high`, and a TTL of an hour.

### Tests

`internal/webpush/pushtest` is a fake push service with failure injection
and a fake clock, which decrypts with the subscription's private key and
checks the claims. Never Apple.

- Payload encryption, with the salt and the sender's key injected,
  reproduces RFC 8291's own example byte for byte.
- VAPID is tested apart from it: ES256 signatures are randomized, so the
  test verifies the signature, its raw encoding and the exact claims.
- Endpoint validation and the dialer's address check each get a hostile
  table.

## What buzzes (A9, P7)

A sync that kicks a pass is not an arrival: startup, an undo and a sync
all coalesce over the same inbox, and a message's date is the sender's to
write. So arrival is something the attention pass observes and writes
down, and a buzz is checked against the message, not its thread.

- **The start is silent.** Mail Gmail received before the server
  process started never buzzes: an account's existing inbox, a restart's
  catch-up, mail that came while pneu was down.
- **An arrival** is a message's first verdict, made while it is unread
  and its oldest file's time is after the process's start and within the
  last half hour by this machine's clock. That time is Gmail's
  `internalDate`, which lieer sets on the file: when Gmail received the
  message, not the sender's date and not when lieer wrote it (mail
  imported through the API can take it from the Date header; accepted).
  Mail pneu itself returns to the inbox, or whose verdict was dropped
  within the hour, is quiet and never arrives. The pass persists the
  observation with the verdict (`arrived`). docs/attention.md's store
  and pass own this, and it is built there ("As built: arrival").
- **A buzz needs that same message,** at the moment of sending, to be
  unread, in the inbox, and `now` by a rule on a verified sender: a known
  correspondent or the user's own rule. A thread at `now` because of an
  older message doesn't lend it to a new one. A correction, a model's
  answer, a replay or a restart's catch-up never makes an arrival.
- **Three ledgers, each reserved before the send:** `buzzed` by (phone,
  subscription version, account, message-id), so a message buzzes a
  device at most once, ever; sickness by (account, state, since); the
  digest by date. A restart or a retry never sends twice.
- The payload: the sender's name, the subject, the thread's path, the
  count of unread `now` threads for the badge. Bounded plain text.
- **An account going sick:** one notification per transition into a state
  that stops mail (an expired token above all), carrying the account's
  name and nothing else.
- **Nothing is silent (P12).** iOS requires every push to show a
  notification, so a notification can't be withdrawn when the mail is read
  at the desk, and there is no push that only corrects the badge. The
  badge is set by a visible notification and by the app when it comes to
  the foreground, and is otherwise stale.

## The digest (P12)

A dead server sends nothing, and that looks like no mail.

- One notification a day at a set hour: how many threads wait in Later,
  and the oldest's age. It is sent on quiet days too, saying so.
- **It is evidence, not a bound.** A digest that arrives says the whole
  path worked that once. One that doesn't could be the server, the tailnet
  check, the subscription, Apple, Focus on the phone, an expired
  notification, or simply not being noticed, and nothing here turns its
  absence into an alarm.
- It is not a monitor. Mail that must never be missed late is what Gmail's
  own "High priority only" notifications are for; whether to leave those
  on is the user's.

## Verify on the device

Recalled from documentation, not tested. Each is checked on the iPhone
before the step that depends on it is called done.

1. Web Push works only for a page installed to the Home Screen, and the
   permission prompt must come from a tap.
2. A Home Screen app's cookies and storage are separate from Safari's, and
   whether they survive eviction and a restore.
3. A subscription can be made on a registration whose scope holds no page.
   If not, back to review.
4. The endpoint's host.
5. What `sub` Apple accepts, and its answer to a bad one.
6. A worker script's response CSP is applied to the worker.
7. `Sec-Fetch-Site` on a Home Screen launch, a link tapped inside the app,
   and a notification's click.
8. `Topic` replacing an undelivered message, and `tag` replacing a shown
   one without a second alert.
9. `setAppBadge` from the worker and from the page.
10. `notificationclick` opening the thread inside the installed app, and
    whether the strict cookie rides along or the one-tap page appears.
11. `pushsubscriptionchange` firing, or not.
12. A server-set `HttpOnly` cookie living its 400 days in an installed app.
13. `Clear-Site-Data` clearing the installed app's storage and worker.
14. A form POST from the pairing page carrying the real Origin.
15. The hostile corpus, attachments and the frame sizing in WebKit.

## Build order

Each step needs the one before.

1. **`internal/tailscale`:** `CertDomains`, key expiry in status and the
   certificate call, with a fake. No listener.
2. **The listener and pairing:** `phones.json`, `pneu phone init | add |
   list | remove | reset`, `phones-reload`, `phone-confirm`, the consent,
   whois at accept, leases, write deadlines, the cookie, the fetch-site and
   Origin checks, the pairing pages, the `Phone` and `PhoneOnly` flags and
   policy classes, revocation's acknowledgement. Served pages: pairing and
   one plain "paired" page. Reviewed before any mail route is reachable.
3. **Mail on the phone:** the hostile corpus in WebKit and the frame's
   narrowed policy, then the app routes, then the touch controls.
4. **`internal/webpush`** against the fake: encryption, VAPID, endpoint and
   address validation, status handling.
5. **The worker, subscribing with its confirmation, the arrival
   observation and the ledgers,** then the account-sick notification.
6. **The digest.**

Steps 2 to 5 each end with the device checks they depend on.

## Decisions that are Jordan's

- **The machine's tailnet name goes public** in Certificate Transparency
  logs with the first certificate. `pneu phone init` asks at the time;
  the choice is to accept it, rename the machine first, or take the
  harder road of a private CA trusted by a profile on the phone.
- **No remote images on the phone** until the image proxy exists. Accept
  that for now, or build the proxy before the phone's mail pages.
- **What else serves HTTPS on this machine's name.** Anything behind
  `tailscale serve` there sees the session cookie when the phone visits
  it. Fine if it is only yours; worth knowing before adding one.
- **Notification text** stays sender and subject, on the lock screen
  unless iOS's own preview setting hides it, and a removal can't recall
  one already delivered.
- **The VAPID contact (`sub`):** a `mailto:` or an `https:` URL that Apple
  will hold against this server. A project URL, or an address.
- **The phone port,** and whether INSTALL.md recommends a tailnet ACL for
  it as it does for the peer port.
- **The digest's hour,** and whether Gmail's "High priority only"
  notifications stay on as a floor.
- **Which iPhone**, and whether an iPad
  is ever a second phone: the design allows several records.
- **The server's theme on the phone, or the phone's own light and dark.**
