# The phone: a tailnet listener and Web Push

Design for PLAN.md "Attention and the phone", steps 3 and 4 of its order.
Verdicts, rules and the model (steps 1 and 2) are docs/attention.md.

Steps 1 and 2 of the build order are built ("As built: steps 1 and 2",
at the end); nothing after them is. Reviewed adversarially (Codex,
2026-12-11) before any code; the numbered notes (P1…) point at that review's findings, and A9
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
  `tailscale.Status`; usually one entry, and `init` takes a name as its
  argument when there are several). An empty list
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
  fetch certificates: root, the node's operator (`tailscale set
  --operator=$USER`), or the uid named in tailscaled's
  `TS_PERMIT_CERT_UID` (the rule as recalled from tailscale's
  documentation). The daemon runs as the user, so one of the last two is
  a prerequisite. `TS_PERMIT_CERT_UID` is the narrower right, so
  INSTALL.md offers it first; operator lets the user reconfigure
  tailscaled entirely.
- **No HSTS.** It applies to a host on every port, and would break any
  plain-HTTP service the user runs under the same machine name.

Not verified while building, because asking issues a real certificate and
publishes its name: the order of blocks in a `type=pair` answer (recalled:
key first; the parser takes either order) and the exact permission rule.
The device checks settle both.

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
  `none` for a navigation the user started (the Home Screen launch);
  what iOS itself asks for without saying is the Home Screen's two
  images and its check of a worker script (docs/phone-local.md, "What it
  means"), and nothing else. A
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

(Steps 4, 5, 6 and 8 as first built. Since 2026-12-21 `add` prints a QR
code, the phone pairs in the browser it opens, and Continue sets a
handoff, not the session: "As built: pairing by QR" below is the
contract.)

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
   policy class, and one script of its own (`/phone/pair.js`), which only
   shows the code field as `ABCD-EFGH` while it is typed, so the phone's
   keyboard never reaches for the dash; the server reads the code with
   or without it.
6. **In the installed app,** enter the code. A Home Screen app may not
   share Safari's storage (verify on the device), so the cookie has to be
   set there. A right code makes an attempt: the daemon mints the session
   token and a six-digit number, keeps both in memory, and answers with a
   page showing the number and a Continue button.
7. The terminal asks for the number on the phone. The command sends
   `phone-confirm <name> <number>` and gets back the token's hash (64 hex,
   all the control socket carries of it) and the confirming daemon's
   instance, writes the record as `paired` with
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
  read from status too (ipnstate carries it, recalled; to be confirmed
  against tailscaled's JSON) and an expired node gets nothing. Any
  doubt, tailscaled not answering included, is no send.
- A 404 or 410 from the push service deletes the subscription only if it
  is still the one the send used.

`pneu phone reset <name>` arms `Clear-Site-Data` (`"cache", "storage"`)
for that phone's next navigation, as `reset-window` does for the desk
(`Auth.ArmClearSite`, the only place the header is set), which also
unregisters its worker. It is not a revocation: the cookie stays, and
the arming lives in the daemon's memory, lost if it restarts before the
visit. `pneu phone remove` is what revokes a copied cookie.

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

The desk's mail frame was safe partly by accident of scheme. Its policy was
`img-src <origin>/part/… data:` plus `https:` when remote images loaded, and
it never allowed `http:` because the app origin, loopback and the LAN are
plain HTTP. (Since docs/trackers.md 4c the desk names no scheme either:
this message's parts, its own generation of the image cache and `data:`.) On the phone the app origin *is* HTTPS, so `https:` would let a
message make the browser fetch any path of pneu itself, and any other
service on the machine's name, with the session cookie attached. The URL
filter checks only the first URL, so a redirect reaches the same places.

- **On the phone a mail frame loads this message's parts, this frame's
  generation of the image cache and `data:`, and nothing else**: the
  desk's one policy since docs/trackers.md 4d, built from the listener's
  origin. Until 4d it was parts and `data:` alone (no remote images, no
  click-to-load); the image proxy is what changed that, as this section
  said it would.
- **What an HTTPS frame may name, and why a message still can't aim the
  cookie.** Every source is a path on the listener's own origin, never a
  scheme (`https:`) nor another host, which a node test holds for every
  combination of valid and invalid bases on both origins. A message
  never writes a path that reaches the server: a remote URL loads only
  as the value the server's map gives it (mailframe.js `mappedPath`: an
  own property, under this frame's base, a canonical number), a URL of
  the app's own origin is dropped before mapping, and the two prefixes
  are validated (`imgBaseFor`, `partBaseFor`) before they're named. What
  an engine admits beyond them (a percent-escaped slash or dot segment
  under a prefix: Chromium matches a path source on the decoded path)
  reaches only `GET /img/{account}/{gen}/{n}` or `/part`, and neither
  answers it with a redirect that leaves. `/img` answers a 200 only for
  its canonical spelling, and another never a 200: the handler's 404,
  the mux's 405 for a path that matches only `POST /img`'s pattern (an
  escaped slash in its last segment), or the phone writer's fixed 500
  for a path the mux would redirect to its clean spelling (a dot
  segment, `//`). `/part` (`loadPart`) doesn't hold a spelling to its
  canonical one: it takes the Message-ID as the mux decodes it and the
  number by `strconv.Atoi` (a sign or leading zeros name the same
  part), answers the part a message by that Message-ID has at that
  number, and a 404 for anything it can't resolve, the mux's cleaning
  redirect the writer's 500 there too. The corpus pins those probes per
  engine on the https origin too (76-phone). On the listener `GET /img` is admitted only as an
  image (`Sec-Fetch-Dest: image`), and `POST /img` only as a same-origin
  mutation with the listener's Origin and the session cookie.
- **What the phone tells a sender.** Mail the cache already holds tells
  no sender anything, on the phone as on the desk. Opening old mail
  (legacy) or mail whose images were evicted asks the server to fetch
  them from the page by itself, so the sender learns when it was opened
  (docs/trackers.md decision 8); mail still in its prefetch pass
  (pending) asks too, which only joins the fetches already in flight.
  That holds on the phone now as it does on the desk.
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

Since the local inbox's 1b, the phone origin has a second worker, the
shell's at `/phone/app/worker.js`, which does answer requests, its own
launch and files only (docs/phone-local.md, "As built: 1b"); what
follows is the push worker's history as it was decided.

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
   number. The number travels only in that notification.
3. Confirmed, it becomes the active subscription and the old one is
   deleted. Until then the old one stays active and mail goes there.
   Three wrong numbers or ten minutes discard the pending one.

**What the confirmation establishes, and what it doesn't.** It proves
the path works end to end, and it stops a subscription posted by
anything that can't also draw on the phone's screen. It doesn't prove
who asked for the subscription. Script running in the phone origin,
with notification permission granted, can show a notification through
the existing registration: having posted its own device's subscription,
it can relay that device's number into a notification on the owner's
phone that looks like pneu's, and the owner then confirms the attacker's
endpoint. No separate origin is available to show the number from (iOS
gives push only to the installed app's own origin), so this is a limit,
not something built around. That adversary can already read the mail;
what it gains is notifications continuing after the script is gone,
until the owner turns notifications off or removes the phone. So `pneu
phone confirm` says what it is confirming before it asks for the
number: the phone's first subscription, or a replacement for the one
confirmed on a date, and a replacement the owner didn't cause by
reinstalling or resetting the app is a reason to answer no and run
`pneu phone remove`.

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

`internal/webpush/webpushtest` is a fake push service with failure
injection and a fake clock, which decrypts with the subscription's private
key and checks the claims. Never Apple.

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

Recalled from documentation, not tested, except where an item says
"Verified". Each is checked on the iPhone before the step that depends
on it is called done. "Verified" means on the owner's iPhone, iOS, in
the Home Screen app, on 2026-12-12, with step 5a's build.

1. Web Push works only for a page installed to the Home Screen, and the
   permission prompt must come from a tap. **Verified:** the prompt came
   from the tap, in the Home Screen app, with no manifest.
2. A Home Screen app's cookies and storage are separate from Safari's, and
   whether they survive eviction and a restore.
3. A subscription can be made on a registration whose scope holds no page.
   If not, back to review. **Verified:** the subscription on the pageless
   `/phone/push/` scope works.
4. The endpoint's host. **Verified:** `web.push.apple.com`.
5. What `sub` Apple accepts, and its answer to a bad one. **Verified:**
   Apple accepted the default `https` contact and answered 201. Its
   answer to a bad one is not tried.
6. A worker script's response CSP is applied to the worker. **Verified**
   as far as the page can tell: the worker's policy shows no warning.
7. `Sec-Fetch-Site` on a Home Screen launch, a link tapped inside the app,
   and a notification's click.
8. `Topic` replacing an undelivered message, and `tag` replacing a shown
   one without a second alert. Not yet tried.
9. `setAppBadge` from the worker and from the page. **Verified:** the
   test notification set the badge and opening the app cleared it.
10. `notificationclick` opening the thread inside the installed app, and
    whether the strict cookie rides along or the one-tap page appears.
    **Verified for the inbox:** tapping the test notification opened the
    inbox in the Home Screen app. A thread's tap is not yet tried.
11. `pushsubscriptionchange` firing, or not.
12. A server-set `HttpOnly` cookie living its 400 days in an installed app.
13. `Clear-Site-Data` clearing the installed app's storage and worker.
    Not yet tried (`pneu phone reset`).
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

Decided 2026-12-11.

- **The machine's tailnet name goes public** in Certificate Transparency
  logs with the first certificate. Accepted. `pneu phone init` still says
  so plainly, with the exact name, before anything is requested, and asks.
- **No remote images on the phone** until the image proxy exists.
- **Nothing else serves HTTPS on this machine's name.** The warning stays
  (What shares the name), and `pneu phone init` prints it once, with the
  consent.
- **Notification text** is sender and subject.
- **The VAPID contact (`sub`)** is the project's URL, not an address.
- **The phone port** is 7321 by default, and INSTALL.md recommends a
  tailnet ACL for it, as for the peer port.
- **The digest** is at 08:00 local time, and Gmail's "High priority only"
  notifications stay on as the floor for the first weeks.
- **One iPhone** to start. The design's several records stay.
- **The phone's own light and dark** (`prefers-color-scheme`), not the
  server desk's theme. The pairing pages follow it now.

## As built: steps 1 and 2

The tailnet listener and pairing. Served on the phone: the pairing form,
the number page, the one-tap page, the paired page and their stylesheet;
no mail, app, `/events` or static app route (`TestListenerRoutes` walks
the table three ways and pins each). Deviations from the design above,
each with its reason:

1. **Its own package, `internal/phone`,** a copy of `peer.Server`'s
   structure (reconcile, leases, sweep, registry, `awaitFinished`) rather
   than that code reused. `peer`'s in-package tests import `web`, so `web`
   can never import `peer`; and the peer listener stays untouched.
   `peer.CheckWhoIs` is reused unchanged. `web` defines the interface it
   asks (`PhoneGuard`) and never imports `phone`; the phone name rule is
   `control.ValidPhoneName` (a lowercase label of at most 32) because
   `web` imports `control`.
2. **Two more control commands:** `phone-state` (the listener's state, a
   closed code, and with `listening` the name served: `init` waits on it,
   `add` checks it first) and `phone-reset <name>` (reset needs the
   daemon; armed in memory, so a restart forgets it). **Four more state
   codes** beside the design's six: `listening` (a listener is installed
   for the name), `starting` (the certificate is being asked for, or the
   first bind is in progress), `bind-failed` (the certificate is held but
   no address could be bound) and `tailscale-down`. They reach
   `phone-state` and the log; the account view doesn't show them yet.
3. **On a client every `pneu phone` verb refuses** with the SSH command to
   run it at the server (`-t`, since `init` and `add` ask). The design
   left SSH forwarding open; refusing is the smaller surface.
4. **One phone policy class so far, `phone-pair`,** for all four pages.
   `phone-app`, `phone-compose` and `phone-worker` come with what they
   serve. Instead of mapping a route's class to a phone twin, the phone's
   policy writer answers only `phone-pair` and `data`; any other class is
   a fixed 500 with no body of the handler's.
5. **The gate pages are served in place,** at whatever path a navigation
   without a session asked for (the `phoneGate` pseudo-route in the
   table's checker): a phone being paired gets the pairing form, a paired
   one the one-tap page. Every other request without a session is a 403.
6. **A request without `Sec-Fetch-Site`, or cross-site, is refused,** a
   navigation another app started included (without it, all but the Home
   Screen's two images and, since 2026-12-15, iOS's check of a worker
   script: docs/phone-local.md, "What it means"). The one-tap page assumes such
   a navigation arrives as `none`; if WebKit sends `cross-site` (device
   check 7), the one-tap page needs that case admitted, by review.
7. **Continue needs the attempt's secret:** a 256-bit value that only the
   number page carries, in a hidden field, compared as a hash. Another app
   on the node, which never saw the number page, can't collect the
   cookie. Continue answers until the attempt's ten minutes are up, so a
   lost answer can be retried.
8. **A code's hash binds the phone:** SHA-256 over a label, the name, the
   node and the code. A pairing record admits its node until the code's
   expiry plus the attempt's ten minutes; then the sweep closes its
   connections. Any change to a record closes its connections (the peer
   rule: the same record) but one: pairing completing (same name, node
   and added time, now paired) carries them over as the paired record,
   so the phone's Continue doesn't land on a connection closed under it
   (a browser needn't retry a POST).
9. **The pairing file** (`phone/pairing`, the daemon's own, push state's
   file rules) is keyed by code hash. Each try is written as reserved
   before it is judged and its outcome before it is answered (Q9). A
   pairing record the daemon never wrote counts for is over at start. A
   file that won't parse ends every pairing in progress and is rewritten.
10. **Timeouts:** every response has a 30-second write timeout (there is no
    stream yet), and a write that times out closes the socket at once:
    crypto/tls's Close would otherwise give its close_notify five more
    seconds on a socket a stalled phone has filled. Read header 10s, read
    30s, idle 60s.
11. **The certificate:** the ask names `min_validity` 336h (the 14-day
    refresh point). A pair that comes back with less left is served while
    valid and asked for again on the failure backoff, never in a loop. A
    renamed name mid-ask is not a failure. The answer's blocks are taken
    in either order; keys are PKCS#8, SEC 1 or PKCS#1. The leaf must not
    be a CA and must name nothing but the domain (no IP, email or URI);
    the chain is checked link by link, not against roots (the phone does
    that). An expiry is noticed at the next reconcile (10s), and
    `GetCertificate` refuses an expired pair before then.
12. **`init`** takes the one name tailscaled offers, or a name as its
    argument when it offers several (pneu doesn't guess which name a
    phone should be given). Its advice for `cert-denied` names
    `TS_PERMIT_CERT_UID` first and the operator second, as INSTALL.md
    does. Both rules are recalled from tailscale's documentation, not
    tested; device check 1 tests the first.
13. **`add`'s candidates** come from status (this user's, untagged), each
    then checked by whois on its first address as the listener checks it.
    At most 16 phones.
14. **`KeyExpiry` and `Expired`** are read into status, for self and peers;
    nothing uses them until sending (step 5).

### Review fixes (Q1–Q12, T1–T10, U1–U6, V1–V6, W1–W3, X1–X3)

Codex reviewed the first build (Q) and then the fixes (T); every finding
is fixed, each with a test that fails without it. Where a later fix
changed an earlier one, the earlier item says what is true now.

- **Q1. "No daemon" only from `phone/daemon.lock`.** The listener takes
  the lock (never replaced) before anything else and holds it until
  `Close` has joined everything (T3), after the control socket is gone.
  The commands say "applies at next start" only when the control socket
  doesn't answer (or answers phones-off) *and* they can take the lock;
  otherwise no ack is "pending". A listener that can't take the lock
  doesn't start, and one that never started acknowledges nothing.
- **Q2. Admissions in flight are seen.** A connection is `pending` from
  accept (T5) to its registration. A reload revokes and
  closes the pending ones of a changed record with the registered ones
  (so `GetCertificate` refuses them) and waits for their admission to end
  before acknowledging.
- **Q3. No phone panic reaches the daemon.** The certificate loop
  schedules from the expiry `fetch` validated, never from `s.pair`. Every
  goroutine the package starts (reconcile, certificate, sweep, each
  listener's accept loop, each admission, each lease timer, each renewal)
  and every method the control socket calls (`Start`, `Reload`,
  `Confirm`, `State`, `Reset`) recovers a panic, logs it, and closes the
  phone listener; mail carries on. Request handlers run on net/http's
  connection goroutines, which recover their own panics; `ConnContext`
  runs on its accept goroutine and does nothing that can panic. Every
  lock is released by a defer (T4), so a recovered panic leaves none held.
- **Q4. Bounds before TLS.** At most 32 connections in all and 8 from one
  source address, taken at accept before whois (T5), and 8 from one node,
  checked after it; beyond them the socket is closed having been sent
  nothing. HTTP/2 streams per connection 32; lease renewals 4 at once.
- **Q5. A definitive negative revokes at once.** whois answering with no
  node at the address (`ErrNoMatch`) closes like a refusal; only a whois
  that doesn't answer leaves the lease to run.
- **Q6. A new consented name ends the old one in the reload.** Under the
  lock: the pair goes, the listeners close, the state is no longer
  `listening`, so `Host`, `GetCertificate` and `Identify` refuse the old
  name; every connection is revoked, closed and waited for before the
  ack.
- **Q7. The sweep reads nothing a reload writes.** A connection's name and
  node are set once, before it is shared; the record (which a completed
  pairing replaces) is read only under the lock. A `-race` test renews
  while pairings complete.
- **Q8. net/http's own answers.** `DisableGeneralOptionsHandler` is set
  (and on the loopback server and the client daemon's, `loopbackServer`,
  and the peer listener, where net/http's own 200 to `OPTIONS *` on
  HTTP/1 came ahead of the worker gate and Auth; `TestLoopbackServerGate`
  sends it at the real `http.Server`);
  `OPTIONS *` reaches the phone handler, which refuses it (400) through
  the phone's policy writer, as is a request on no registered connection
  (`track` answers through `web`'s `PhoneError`, or closes without an
  answer). What net/http still answers itself, only ever to a node that
  passed whois, the bounds and a TLS handshake for the name: on HTTP/1.1
  a malformed request line, header or Host (400), oversized headers
  (431), an unsupported transfer coding (501) or version (505), all fixed
  text/plain with no request text in them, and an `Expect` other than
  `100-continue` (417, empty). `100 Continue` itself is sent only when an
  admitted handler reads the body. On HTTP/2, protocol errors are
  `RST_STREAM` or `GOAWAY` frames; a connection-specific header is a 400
  (text/plain, nosniff, naming the header from a fixed list); a header
  list over the limit is a 431 with net/http's fixed HTML line. A read
  timeout closes without an answer. None of these carries the policy
  headers; none can be routed through the policy writer without
  replacing net/http's parser, so they stay, listed here.
- **Q9. Tries are written before they are judged.** `EnterCode` and
  `Confirm` write the count as reserved (`open`), judge, then write the
  outcome. A failed reservation judges nothing; a failed outcome write
  ends the pairing, and the `open` try left in the file ends it at the
  next start. A pairing the daemon never wrote counts for is over at
  start (`pneu phone add` gets the daemon's ack, which follows that
  write).
- **Q10. Listening means a listener.** The state is `listening` only
  once a listener is installed for the certificate's name, and
  `phone-state` names that name; every bind failing is `bind-failed`.
  `init` says "Listening" only for the name it set up, and `add` refuses
  until the listener serves the consented name.
- **Q11. A restart ends a pairing, and `add` says so.** `add` notes the
  daemon's instance before it writes the pairing; its last
  acknowledgment is retried (five tries) while that same daemon answers.
  Any other daemon means the token and Continue's secret are gone:
  remove the record and pair again, never "press Continue". A lookup that
  doesn't answer is not a restart (T7).
- **Q12. Reset says what it does.** It clears the installed app's cache
  and storage at its next visit, lost if the daemon restarts first; it
  signs nothing out, and `pneu phone remove` is what revokes a copied
  cookie. Device check 8 says so.
- **T1. An initialization barrier.** `Start` takes daemon.lock, reads the
  pairing file and installs the first generation before it serves a
  reload, a confirm or a reset; one that arrives sooner is refused, so it
  can't meet an empty ledger and count an exhausted or used code's tries
  again from zero. The ledger also refuses a write before it has been
  read.
- **T2. A revoked connection is owed to every later reload.** A reload
  waits for every revoked connection not yet finished, not only those it
  revoked itself, so a retry of a rename (or of anything) can't
  acknowledge while an old handler still runs.
- **T3. Close joins before it unlocks.** After closing the listeners and
  every connection it waits, within `JoinWait` (5s), for every admission
  to end and every connection's handlers to return, then fences the
  pairing file (under the pairing lock: nothing in the process writes it
  again), and only then releases daemon.lock. Past the bound it keeps
  the lock: pneu is exiting, the fence (if it was reached) stops any
  write, and the kernel releases the flock only once no thread of the
  process is left. Concurrent `Close` callers all wait for the one
  completion.
- **T4. Every lock is released by a defer.** The hand-unlocked sections
  are now small functions: `swapGeneration` (apply), `reconcileState`,
  `install`, `settle`, `certNeed`, `sweepCollect`, `renewed`, `lapsed`
  (expiry), `verify`, `selfSnapshot`, `recordForNode`, `holdLock`,
  `markStarted`, `running`, `beginClose`, `dropLock`, `registryEmpty`,
  `fenceLedger`, the connection's `revokeSelf`, `markServed`, `enter` and
  `exit`, and pairing's `livePairings`, `recordNamed` and
  `pairingRecord`. An admission owns its socket through a deferred
  cleanup until registration hands it over, so a panic anywhere before
  that closes the socket and gives its place back.
- **T5. Places are taken before whois.** A connection takes its place in
  all and for its source address at accept, before anything is asked;
  over either bound it is closed at once, with no goroutine and no
  lookup. Whois moves the place to the verified node (its own bound
  checked in the same section) and every exit gives it back once. One
  source at its bound with slow lookups neither runs more of them nor
  holds up another address: the per-listener admission semaphore, which
  such a source could fill, is gone.
- **T6. No peer bytes in the log.** A failed handshake is logged as a
  fixed category (another name, timed out, closed, failed) with the
  phone's record name and its TCP address, never crypto/tls's error,
  which can quote the ClientHello. What net/http hands `ErrorLog` (a bad
  HTTP/2 preface, quoted) is reduced to a fixed category too, without
  the connection, which net/http names only beside those bytes.
- **T7. Only a different instance is a restart.** `add`'s last step
  reads the daemon's instance in up to five rounds; a lookup that fails,
  times out or answers garbage is asked again. Only a different valid
  instance says "restarted"; if none answers conclusively, `add` says it
  couldn't confirm and to press Continue, removing and pairing again only
  if the phone says the pairing is gone.
- **T8. Server and client checked apart.** The control test reads the
  server's raw `phone-state` replies, and the client's parser
  (`parsePhoneState`) is fed malformed success replies directly.
- **T9. Tickets tested for real.** Two connections share a client session
  cache, the first carrying a request so post-handshake messages are
  read: the client is given no ticket and the second is a full
  handshake. With tickets turned on (a test-only switch) the same
  fixture sees them.
- **T10. Nothing about one machine.** The permission prerequisite is
  described for any install, and the docs and tests touched here no
  longer describe the machine they were written on (the LocalAPI test's
  fixtures now use invented IDs and addresses).
- **U1. A sleep ends what it would have stretched.** Go's monotonic
  clock stops in suspend, so the listener's clock is the wall clock
  without it (`Round(0)`), and every pairing deadline is made from it
  and compared with it; a lease runs on it and on the awake monotonic
  clock both (W1), at admission, renewal and use. The wake
  watch (`internal/wake`) calls `Woke`: every connection, those still in
  their handshake included, is revoked and closed (the phone reconnects
  through whois), and every pairing in progress ends, in the pairing
  file too; `pneu phone add` starts it again.
- **U2. An unreadable phones.json fails the start.** The listener
  doesn't start and lets `daemon.lock` go: a later reload of the
  generation it couldn't read would have counted an exhausted code's
  tries from zero. pneu runs without phones until it restarts with the
  file readable, and that start reads it as the first generation, where
  a pairing the pairing file doesn't hold is over.
- **U3. One bound from shutdown's entry.** `Close` cancels the listener's
  own context first, which every tailscaled call and the certificate
  request run under, and joins admissions, handlers and control calls
  within 5s of being called. A control call (`phones-reload`,
  `phone-confirm`, `phone-reset`) returns `shutting down` as soon as
  `Close` begins, whatever it waits on, so the control socket's close
  never waits on the phone; `Close` itself waits for the call, within
  the bound. Past it, `Close` returns `ErrCloseTimeout` and keeps
  `daemon.lock` until the process exits. pneu runs the phone's `Close`
  on its own goroutine, first, beside the mail's shutdown: an in-flight
  sync is neither cut short nor held up by it, and `TimeoutStopSec`
  (660s, for that sync) covers the phone's 5s.
- **U4. A refused answer logs no path.** When the phone's writer refuses
  a class (a path the mux cleans reaches its redirect), the log says
  `phone: refused a <class> answer (<method> <pattern>)` from the route
  table, or `no route`, never the request's method or path.
- **U5. The confirming daemon is the one checked.** `phone-confirm`
  answers `ok <session hash> <instance>`, the confirming daemon's
  instance, and `add`'s last step checks that one: a pneu restarted
  while the user picked the phone took the code and holds the token, so
  the pairing is not reported lost.
- **U6. Backoff belongs to a name.** A certificate request for a name no
  longer consented records neither its failure nor its success, and the
  certificate loop starts a new name with no backoff, retry or renewal
  time carried over.
- **V1. A lapsed lease is never renewed.** A renewal whose whois answers
  after the lease ran out (a sleep while it was asked,
  before the wake watch saw it) closes the connection instead.
- **V2. A pairing a wake interrupted says so.** A wake that drops a
  confirmed pairing's token remembers that pairing's session hash. A
  reload that makes its record paired with that hash still makes the
  generation live, but answers `interrupted <name>…` in place of the ack,
  on every reload until the record is removed or paired anew. `add`
  says the pairing was interrupted and to remove and add the phone again;
  any other command takes the generation as live, and so does `add` when
  only other phones are named.
- **V3. A wake's unwritten end is written later; the rest declined.**
  When a wake's write of the ended counts fails, the daemon remembers it
  and writes them again on every sweep until one succeeds; any other
  write of the pairing file carries them too, since it writes every
  count. Declined: a restart before that write succeeds, within the
  code's ten minutes, still reads the earlier counts (pneu stores no
  clock information to tell). The code works only from the node it was
  issued to, for what is left of its ten minutes, and still needs the
  number confirmed at the server's terminal.
- **V4. Shutdown signals before it locks.** `Close` marks itself closing
  (its own small lock, which nothing else holds) and cancels the
  listener's context before it takes any lock a stalled call could
  hold, and everything after that runs under the 5s bound. A control
  call is refused at its entry from then on, and one already waiting
  returns "shutting down", so a reload stalled while holding the
  listener's lock holds up neither `Close` (`ErrCloseTimeout`, lock
  kept) nor the control socket's close. The pairing file is fenced
  before anything is waited on.
- **V5. A failed start answers phones off.** Once `Start` has failed,
  `phones-reload`, `phone-confirm`, `phone-state` and `phone-reset`
  answer as a daemon without a phone listener, so the commands give
  their restart guidance and decide "no daemon" by the lock, not
  "starting" and "pending" for ever.
- **V6. An unread reply ends add.** No versioned command: the reply
  changed only within this unreleased branch, and the command and the
  daemon are one binary. A `phone-confirm` answer that is neither an
  error nor a reply this build reads ends `add` with "the running pneu is
  another version than this command; update pneu, or restart it", never
  showing the reply and never asking for the number again.

The peer listener's review (W1–W3) found the same lease arithmetic here,
and it is fixed the same way, with the peer listener's `peer.Clock`:

- **W1. A wall clock stepped back doesn't stretch a lease.** A lease
  has a wall-clock deadline (a suspend) and an awake-monotonic one (a
  backward step), and has lapsed when either has passed; its time left
  is the smaller, at registration, `Identify`, the sweep and the timer.
  Pairing deadlines stay on the wall clock alone.
- **W2. A lease runs from before its whois.** The accept's whois and
  each renewal's take their reading before asking, and the renewal
  compares the old lease and dates the new one from one reading under
  the lock, so a suspend while whois is asked comes out of the lease.
- **W3. The sweep doesn't ask about a lapsed lease.** It revokes lapsed
  connections in its locked scan and closes them after, asking whois
  only about leases it can still renew.

The second pass (X1–X5; X4 and X5 were tests):

- **X1. Declined: a pairing code's ten minutes are wall-clock time
  alone,** so a clock stepped back could stretch them. The code is
  single-use, works only from the node it was issued to, has five
  tries, and still needs the number confirmed at the server's terminal;
  its expiry is persisted as wall time so a restart can honour it.
- **X2. No TLS on a stale whois.** `verify` refuses a connection whose
  lease, dated from before the accept's whois, has already lapsed (a
  suspend while it was asked), instead of marking it verified; the
  admission's cleanup gives its places back.
- **X3. A renewal rechecks before it asks.** A renewal takes its reading
  under the lock as it starts, after waiting its turn behind
  `maxRenewals`: a connection revoked meanwhile isn't asked about, and
  one whose lease lapsed meanwhile is closed without asking.

Device checks for this step, on the iPhone, in order. Verify on the
device's numbers are in brackets.

1. At the server, run `pneu phone init`, type `yes`, and see it end with
   "Listening on https://<name>:7321/" (if it says `cert-denied`, set only
   `TS_PERMIT_CERT_UID` first and note whether that alone is enough).
2. From another of your machines that isn't paired, run `curl -v
   https://<name>:7321/` and see it fail at the handshake without a
   certificate.
3. Run `pneu phone add iphone` and see the iPhone in the list, with no
   tagged node and no other user's node.
4. Open the printed URL in Safari and see the pairing form, light or dark
   to match the iPhone's appearance setting.
5. In Safari tap Share, then Add to Home Screen, open pneu from the Home
   Screen, enter the code, type the number it shows at the terminal, tap
   Continue, and see the paired page [14].
6. Close the Home Screen app from the app switcher, open it again and see
   the paired page; then open the URL in Safari and note whether Safari
   shows the paired page or the pairing form [2, 12].
7. Tap a link to the URL from Notes and note whether you see the one-tap
   page or a 403 "cross-site request refused" (deviation 6) [7].
8. Run `pneu phone reset iphone`, open the Home Screen app, and see that
   it still shows the paired page, since a reset clears cached pages and
   stored data but not the sign-in (nothing is stored yet, so [13] waits
   for the step that stores something).
9. Run `pneu phone remove iphone`, see it say live and closed, open the
   Home Screen app and see it no longer load pneu.

## As built: step 3a

The groundwork for mail on the phone: the frame's narrowed policy, `/part`
held to the part sandbox, the phone's page classes, and the hostile corpus
in WebKit. No mail route is reachable on the listener yet; no existing
route carries `Phone`, and `TestListenerRoutes` still pins that. The tests
serve the phone handler a copy of the table with the thread and part
routes flagged (`phoneHandler`'s table argument, tests only), the way the
step that adds them will.

- **The phone's frames are parts-only.** A page served on the listener
  says so on its body (`data-images="parts"`, from `Page.PartsOnly`, set
  only by `phoneOf`), and app.js and the attachment viewer then render
  every mail frame with `partsOnly`: `img-src` is this message's parts
  and `data:`, whatever remote images would say, and there is no
  click-to-load button. An attachment's frame (HTML, Markdown) takes its
  message's prefix from the attachment's own server-rendered link
  (viewer.js `partPrefix`), on the desk too, where the viewer had named
  every account's parts (`/part/`); on the phone a missing or invalid
  prefix leaves `img-src` `data:` alone, never `/part/`, which there is
  every account's parts on an https origin. The policy's origin is the page's `data-origin`,
  which on the phone is `Server.origin(r)`'s phone case, the listener's
  own `https://<name>:<port>`, never a header. `cspFor` drops `https:`
  for `partsOnly` and the sanitizer drops remote `srcset` candidates for
  it as well, two layers each enough alone; a node test holds that the
  phone's policy never names a scheme source but `data:`, and the corpus
  holds the page, the viewer and the frames to it in both engines. The
  desk's and a peer's pages and frames are unchanged, and pinned so.
  *Replaced by docs/trackers.md 4d (2026-12-14):* the phone's frames
  now have the desk's one image policy and its map, control and ask;
  `Page.PartsOnly`, `data-images="parts"` and `partsOnly` are deleted.
  What stays from here: the policy's origin is the listener's own, and
  an attachment's frame with no valid prefix names `data:` alone (and
  now has no image base, control or ask either, on the desk too).
- **`/part` on the phone serves a PDF as an attachment under
  `part-sandbox`,** for a fetch, a range, a navigation, a frame or an
  embed request alike: the request's shape never chooses the class.
  `partInline` and `partView` decide the disposition and the viewer kind
  together, so the thread page's link never asks for a viewer `/part`
  would refuse, and a test walks every link on
  the phone's page against what `/part` answers it. `Checker` with
  `Phone` judges a part's disposition by `partInline` too, so an inline
  PDF fails the phone's contract even under the part sandbox. The phone's writer
  refuses `part-pdf` outright (a fixed 500), as it refuses every class
  not its own.
- **`phone-app` and `phone-compose` exist now, with `worker-src 'none'`:**
  byte for byte `app` and `compose`. The listener's writer maps a phone
  route's `app` and `compose` to them at the final header write (any
  other HTML answer, such as the mux's canonicalizing redirect, stays
  `app` and is refused), and
  `Checker.Check` knows the mapping: on the phone a route's app class
  answers only as its twin, and off it the twins and `phone-pair` never
  answer. The worker's URL goes into `worker-src` with the worker itself
  (step 5): allowing a worker the server doesn't serve, before the
  `phone-worker` class and the refusal of every other `Service-Worker`
  request exist, would be an allowance nothing holds to its one script.
  The mapping is what step 3's routes need, and is tested now.

### The corpus in WebKit

`ENGINE=webkit` runs the same harness in WebKitGTK 2.54 (WebKit2 4.1,
driven through PyGObject by `testdata/hostile/webkit.py`), headless on a
private broadwayd, in user, network, mount and pid namespaces of its own:
no privilege, no window, nothing reachable but its loopback (testdata/
hostile/README.md says how, and how a DNS query or a stray proxy request
fails the run). `go test ./testdata/hostile` runs both engines and skips
one that isn't installed, or one whose resolver can't be redirected
without writing outside a private mount. Every check that runs passes in
both. Where WebKit differs:

- **A parent's listener on a frame without `allow-scripts` never runs.**
  Chromium runs listeners the app adds to a mail frame's document; WebKit
  holds the frame's no-script rule to them too. It fails safe: nothing in
  a frame runs. What the app loses on the phone is key forwarding from a
  focused frame, which a touch screen barely needs, and the fold's open
  state across a repaint (the `toggle` listener); the frame's sizing
  doesn't depend on a listener in the frame and holds (62). The harness
  probes for this and records the checks that observe through such a
  listener (CSP violation events, key forwarding, the page's keys from a
  frame) as skipped, never passed: three page checks wholly and nine
  cases' violation or key checks, each printed. The net log and the
  servers' logs remain the evidence that nothing loaded. run.sh pins the
  capability per engine and the exact inventory of skipped (case, check)
  pairs (Chromium none; WebKit those twelve), and any recorded failure
  fails the run whatever else the case says, so a change either way
  fails it.
- **A redirected image carries no `SameSite=Strict` cookie in WebKit, and
  does in Chromium** (67, the desk; run.sh pins each). Both mark it
  `cross-site`, `no-cors`, `image`, which `Auth` refuses (below). Neither
  matters on the phone, where nothing remote loads.
- **Serialization and layout:** computed `font-family` drops the quotes
  (45 compares without them), and the button guess in 55 picks the other
  of the two real buttons to the same order (its `engines` entry; never
  the footer's link).

### Found on the desk, and fixed

On the desk, with remote images on (then the default but for spam; since
docs/trackers.md 4c no frame's policy names a remote host), an image,
a `<style>` `url()` or a style attribute's `url()` on any https host that
answers 302 to the app origin lands there, since a source's path is
ignored after a redirect and the app origin is a host-source in
`img-src`. Chromium sends the `SameSite=Strict` session cookie with it
(`Sec-Fetch-Site: cross-site`), and `Auth` admitted a GET on the cookie
alone, so every GET route answered: list, search, thread, body and part
reads, `/events` (a subscription held until the image's connection
closes), the attention preview (a verification slot, notmuch, the mail
files, DKIM lookups and a pending token, so repeated it starves the
user's own corrections) and the unsubscribe previews. The sender read
nothing back, but the load was real.

`Auth` now refuses, before anything else but the Host check, any
`same-site` request, navigation or not, and any `cross-site` one unless
it is a GET or HEAD top-level document navigation (`Sec-Fetch-Mode:
navigate`, `Sec-Fetch-Dest: document`), with a fixed 403 through the
policy writer. Another port of `pneu.localhost` is the same site and
gets the strict cookie (cookies aren't port-isolated), so even its
navigation would reach any GET route as the user, and nothing legitimate
navigates here from there. A cross-site navigation carries no strict
cookie, so it goes on to the cookie and nonce checks and reaches only
`/open` with a valid nonce: `pneu open`'s launch (`none`) and a link
opened from another app keep working. A request with no `Sec-Fetch-Site`
(a non-browser client, an older engine) is judged as before. The client
daemon shares `Auth`, so it refuses before proxying; the peer and phone
listeners have their own guards and are unchanged. Case 67 now requires
each of the three redirects to reach the remote host, arrive at the app
origin as another site's image fetch and be refused there, in both
engines.

A link in mail to pneu itself was the other way in. The frame keeps
`allow-same-origin`, so a link's initiator is the app, and the tab it
opens is a same-origin navigation with the cookie: one click on a hostile
link would run the attention preview or open any GET route. mailframe.js
now drops the href of any `a` or `area` (SVG's included, `xlink:href`
too) whose URL, once parsed, has the app's origin (the page's
`data-origin`, on the phone the listener's), keeping its text; the
attachment viewer's frames go through the same code. Case 71 spells the
origin every way the parser folds into it, in both engines, and the
harness checks every case for a surviving link to the app independently
of mailframe.js; the `o` guess offers none of them.

Declined: refusing document navigations on the routes only the app's
script fetches (`/body`, `/part` and the like). With same-site refused
outright, a cross-site navigation cookieless, and mail unable to link to
the app, the navigations that reach those routes come from the app's own
pages.

## As built: the Home Screen icon

iOS keeps the icon it reads at the moment a page is added to the Home
Screen, for the life of that Home Screen app: a wrong one stays until
the app is deleted and added again. So the icon is in place before the
first add, and three things about it are deliberate.

- **The file.** `brand/touch-icon.svg`, rendered once to
  `internal/web/templates/phone-icon.png`: 180 pixels, opaque, the petit
  bleu to every edge with the mark in stamp red at 60% of the side (the
  fixed colours, since a phone has no Omarchy theme). No rounded corners
  and no transparency: iOS cuts the corners itself and paints
  transparency black. Regenerate with
  `rsvg-convert -w 180 -h 180 brand/touch-icon.svg` and strip the alpha
  channel.
- **The link.** Both the pairing page and the app's pages on the phone
  carry `<link rel="apple-touch-icon" href="/phone/icon.png?v=…">`, the
  `v` being the first 8 hex of the file's SHA-256 (`TestPhoneIcon` holds
  them together), so a changed icon is a changed URL and never Safari's
  stored copy of the old one. The app's pages also carry the
  `apple-mobile-web-app-capable` and `-title` tags the pairing page had,
  so a page added after pairing opens as an app named pneu too.
- **The route.** `GET /phone/icon.png` is `PhoneOnly`, `Pairing` (no
  session: the page is added before it is paired) and `Icon` (renamed
  `HomeScreen` when the launch images joined it: "As built: launch"),
  the one route whose request need not say where it came from. iOS fetches the
  icon itself when the user taps Add to Home Screen, outside the page,
  and what that request carries isn't documented: it may have no
  `Sec-Fetch-Site`, or `none`. So for this route alone a GET or HEAD
  with no `Sec-Fetch-Site`, `none` or `same-origin` is served, and
  `same-site` and `cross-site` are refused as everywhere. Everything
  else holds: the connection is a live phone's (whois at accept,
  `Identify`), Host is the certificate's name, the answer is `data`
  with `image/png`. What a request without the header can get is one
  public file, the same for everyone, that is in this repository. The
  exemption is for the path exactly as written, not a spelling the mux
  would redirect or decode to it.
- **The pairing page's policy** gains `img-src 'self'`: if WebKit loads
  the touch icon through the page, `default-src 'none'` alone would
  block it. The page's one script is its own and nothing of anyone else's is in it,
  and the only image on the origin a phone without a session can read
  is the icon.

Not done: a web app manifest (it comes with the worker step, and iOS
prefers the `apple-touch-icon` link over a manifest's icons anyway) and
tinted or dark variants.

On the device, before tapping Add: the Add to Home Screen sheet shows
the icon it will keep. If it shows a screenshot of the page or a letter
instead of the red p on blue, cancel: the icon didn't load, and adding
would keep the wrong one. (A refused request isn't logged, so the cause
has to be found another way: Safari's Web Inspector from a Mac, or a
temporary log line.)

## As built: step 3b

The app's routes on the phone listener. A paired phone with its session
now gets the inbox at `/`, where the paired page was; the pairing form,
the number page and the one-tap page are unchanged. `TestListenerRoutes`
pins loopback's, the peer's and the phone's route sets by name (the first
two exactly as they were), walks every route of the table through the
phone's handler, and `TestPhoneAffirmative` shows a route added without
`Phone` doesn't exist there.

**On the phone,** each for a reason:

- **The nine index views** (`/`, Later, Noise, Starred, Sent, All, Spam,
  Trash, `/search`): reading is what the phone is for. The tube's stations
  are links, so every view is a tap away.
- **`/t/{account}/{thread}`, `/body/…`, `/part/…` and its `/zip` listing:**
  the thread page and the reads its script and the attachment viewer make.
  `/part` keeps step 3a's rules (a PDF a sandboxed attachment).
- **`GET /img/{account}/{gen}/{n}` and `POST /img/{account}/{msgid}`**
  (since docs/trackers.md 4d): the phone's frames have the desk's image
  policy, so its pages ask for a message's remote images and load them
  from the cache as the desk's do. `GET` is an image load only (any
  other `Sec-Fetch-Dest`, a `none` navigation included, is refused, as
  are `same-site` and `cross-site`), on the canonical path only, never
  partial and never a redirect; `HEAD` answers 405, since only pages,
  versioned static files, parts and the Home Screen's routes take one
  there and nothing of ours HEADs an image. `POST` is a same-origin
  mutation with the listener's Origin and the session cookie, like
  `POST /tag`. `/body` sends a message's image fields (`gen`, `state`,
  `images`, `failed`) on the phone as on the desk.
- **`GET /avatar/{account}/{hash}`** (since docs/contacts.md, step 4):
  a sender's photo on the thread's card, which only the phone draws. It
  keeps `GET /img`'s rules (an image load only, `part-sandbox`, never
  partial, never a redirect, `no-store`), answers only `image/jpeg`, and
  answers a hash the account's current contacts index doesn't name with
  the same 404 as any other path.
- **`/static/`:** the page's scripts, stylesheet and favicon.
- **`/events`:** the server's hub itself, as designed. Each of its writes
  gets the listener's write timeout of its own (`web.PhoneWriteWait`,
  which `phone.WriteTimeout` is), renewed before every write, so a stalled
  write still ends the stream within 30 seconds and an idle one, kept
  alive by the 25-second comment, doesn't. Tested over HTTP/1.1 and
  HTTP/2 against a shortened timeout.
- **`POST /tag`** (archive, trash, spam, star, unread, read, undo): the
  writes the page already makes. Opening a thread marks it read, as on
  the desk; the rest have no touch control yet (3c), and the route is the
  same whatever starts the write. On the phone a write names only
  messages, never a thread, and an undo names its write (review fixes,
  below).
- **`POST /sync`:** a load or a return to the app asks for one (below),
  as the desk's return to the window does, spaced on the server
  (`PhoneSyncGap`).
- **`POST /attention`, `GET /attention/{account}/{msgid}`, `POST
  /attention/rule`:** the correction the design gives a row control.
- **`POST /accounts/{account}/pull`:** the account strip's Retry now on a
  stopped first download, a button the phone's page shows and a tap
  reaches. It only queues the pull that retries by itself anyway.

**Not on the phone:**

- **`/open`** (its nonce launch is the desk's) and **the reauth routes**
  (their consent ends at the server's own port 8080), as designed. The
  page on the phone shows a reauth account's line as the command to run
  at the server, `pneu account auth <name>`, with no Reconnect or Cancel.
- **`/theme.css`:** the design served the server's own, but the later
  decision is the phone's own light and dark. The phone's page doesn't
  link the sheet and ignores SSE `theme`, so app.css's own
  `prefers-color-scheme` palette applies, and nothing of the desk's
  config reaches the phone.
- **Compose, reply, `/send`, `/addresses`:** not here at step 3b, since
  the design didn't answer two things a send on the phone raises: a lost
  draft id resends, and iOS suspends an app with a `POST /send` in
  flight. docs/phone-compose.md answers both and puts them on the phone
  (its "As built: piece 1": `GET /compose`, `GET /reply/…`, `POST
  /send`, the new `POST /send/settle`, the four `/outbox` routes and `GET
  /addresses`).
- **The unsubscribe preview, result and action:** no control on the phone
  reaches them (the design's list of controls has none), and a mailto
  unsubscribe is a send, with the question above.
- **`/gmail/…` and `GET /status`:** nothing on the phone's page asks for
  them; `/gmail` is the `v` key alone.

**The guard** is step 2's, rules tightened: `Sec-Fetch-Site: none` is
admitted only on a GET or HEAD top-level navigation (the Home Screen
launch), as the design says, and with a session only to a page (review
fixes, A6); a fetch, a POST, a frame or a stream must be `same-origin`. `same-site` and `cross-site` were already refused
outright, navigations included, before `Identify` (deviation 6): stricter
than the desk's `fromElsewhere`, which lets a cross-site navigation reach
`/open`. The phone has no `/open`, and a navigation another app started
is the one-tap page's question (device check 7), so no desk rule is
needed here. Origin, Host, `Identify` and the `__Host-` cookie are
unchanged; `X-Pneu-Window` is still only a hint. Writes from the phone go
through the same handlers as the desk's, so a first pull's read-only
refusal, the view generation and its `view` event to every stream hold
both ways (`TestPhoneWrites`). In the web tests every answer the phone's
writer gives, refusals before the guard included, is checked with
`Checker{Phone: true}` and the listener's origin.

**The page on the phone** (`Page.Phone`, `data-phone`): the listener's
origin from `Server.origin`, parts-only frames (3a; since
docs/trackers.md 4d, the desk's one image policy), no theme link,
`resume.js`, and the desk's markup otherwise. The desk's and a peer's
pages are byte for byte as before (the hostile harness's checked-in pages
still match).

**Coming back (P8):** `resume.js` (node-tested) holds the phone's one
stream. A pageshow from the back-forward cache, or becoming visible after
being hidden, closes it and opens another; nothing is refreshed and no
sync is asked for until that stream's hello, which reconciles the list
and the open thread against its generation, and only then the return's
sync goes out (at most one per 20 seconds across the app's pages, counted
once the server says it queued one). A load goes the same way: a Home
Screen app opened cold has no `pneu open` to ask for its sync; one
loaded in the background waits until it is first shown. A refresh armed
before the page went hidden waits for the new hello, which re-arms it if
anything is still stale. Both events
of one return open one stream, in either order; a hello from a stream
already closed is dropped. On the phone the desk's own return (the
focus sync, the back-forward cache's reload by stored generation) is not
wired. The desk is unchanged: only the phone's page loads resume.js.

**Layout:** at 390 CSS pixels in portrait, triage.js's layout is one pane
with the tube folded to its icons; a list is a page, a thread is a page,
and the tube's stations go between them. Seen in Chromium at that width
on the fixture (scripts/screenshot, the desk's page, which lays out the
same): a thread reads well. A list row keeps its sender column and cuts
the subject to a few characters, so a list reads by sender and date
alone; that is the row's phone layout, 3c's with the row controls. Also
for 3c: the key bar along the bottom names keys a touch screen has none
of, and nothing but the tube leads back from a thread, since a Home
Screen app has no back button.

**For 3c:** the row's phone layout and its controls (a press-and-hold
sheet), the thread's actions as controls, a tappable undo beyond the
toast's button, entries for search, compose and sync details, the key
bar's place on a phone, a way back from a thread, and compose itself
once its questions are answered.

Device checks this step depends on, on the iPhone (Verify on the
device's numbers in brackets):

1. Open pneu from the Home Screen and see the inbox in the phone's light
   or dark, with no request refused: `Sec-Fetch-Site` arrives on every
   request, `none` on the launch [7].
2. Open a thread with an HTML body and an image attachment, and see the
   body framed and sized, and the image inline [15].
3. Leave the app open for a minute and see it stay current: archive a
   message on the desk and see it leave the phone's inbox.
4. Switch to another app for a minute, come back, and see the page catch
   up (archive something on the desk meanwhile) with no reload flash and
   one stream (Settings, Safari, Advanced, Web Inspector from a Mac, if at
   hand).
5. Tap a station in the tube to go back from a thread; note whether the
   edge swipe goes back too.
6. Close the app from the app switcher, reopen it, and see the inbox
   without the pairing page [12].
7. Open a PDF attachment, then long-press its link and open it from the
   menu: a navigation that menu starts may arrive as `none`, which only a
   page may take now (A6); if it does, it gets a 403, and the viewer's own
   tap still works.
8. During an account's first download, leave the inbox open for a minute:
   it refreshes about every 20 seconds, never in a loop (A2).

### Review fixes (A1–A8)

A review of the step found no way to mail without the cookie and a live
phone; these change what the phone may ask for and how its page asks.

- **A1, a write names what the page rendered.** tag.go resolves `thread=`
  to the thread's messages as they are now, so a reply that arrived after
  the render goes with it: archive, trash or spam of a thread past 500
  ids sends `thread=` alone, and unstar with `thread=` takes every flagged
  message in the thread. On the phone `/tag` refuses any `thread=` (400),
  and the page sends exactly the ids it rendered, one action one request
  (B1–B3 below). The desk was unchanged then: it sent `thread=`
  with every write, so its unstar took the thread's flagged messages as
  they were, and its removal of a thread past 500 ids was the thread
  form. It has since followed (SPEC.md, Thread page "Actions"): it sends
  no thread, its unstar takes the flagged among the ids it rendered, one
  write takes up to 5,000 ids, and `/tag` refuses a thread without ids
  everywhere.
- **A2, a hello's accounts don't refresh.** Every page started its
  download clock at zero and took hello's accounts as news, so during a
  first download's content phase every hello refreshed the list; in one
  pane a refresh reloads the document and the next page's hello did it
  again, a reload loop. That was the desk's too, in any window narrow
  enough for one pane (a split refreshes in place: one extra fetch per
  stream, no loop). Now the document's first hello sets the clock and
  refreshes nothing, since the page was just drawn, on both
  (`triage.js` `pullRefresh`; B5 below).
- **A3, a phone's syncs are spaced on the server.** The engine coalesces a
  burst into one more run but not a steady stream, so a page asking
  during every run would run gmi back to back, past a failing account's
  backoff, against the Gmail quota. A phone's `/sync` and a first pull's
  Retry take an account at most once a minute (`PhoneSyncGap`); one
  inside it is answered as taken and neither queues nor announces
  anything. The desk's `/sync`, `pneu open` and the engine's own schedule
  are not spaced.
- **A4, declined: account errors reach the phone as text.** A lock
  failure's path, gmi's last line and a reauth error show in the phone's
  account strip and its `/events`, as on the desk. The rule against
  server text is a client daemon's: it must not trust or relay another
  machine's words. The phone is the owner's own paired device, served by
  the server itself, reading their mail. Everything is still rendered as
  plain text.
- **A5, an undo names its write.** Without an id the server undoes the
  newest entry on its ring, which may be the desk's. On the phone `/tag`
  refuses an undo with no id (400). The desk's page always sends the id
  of the entry it pops; the server's id-less undo stays for the desk.
- **A6, launches reach pages; HEAD reaches what may be HEADed.** A `none`
  navigation with a session reaches only a page (the nine views and the
  thread), not a preview that takes a slot and issues a token, a part or
  a stream; without one it gets the gate, whose link is the path asked
  for only when that is a page. net/http answers HEAD with the GET
  handler, so HEAD reaches only a page, a static file or a part, and
  anything else gets 405 before any work. Device check 7 covers a
  long-pressed attachment link, which may arrive as `none`.
- **A7, a stale page neither loses its sync nor refreshes early.** The
  sync's time was recorded as it went out, so a hello's reload that
  cancelled it left the next page holding off for 20 seconds; it is
  recorded once the server says it queued one (B6), so a sync a
  navigation cut short is still owed (the server's spacing absorbs one
  that got through unanswered). A refresh timer armed before the page went hidden could
  fire on restore ahead of the new hello; on the phone every refresh
  waits for the current stream's hello (`resume.js` `settled`).
- **A8, the deadline tests measure the deadline.** The hub's per-write
  wait is injectable (`Hub.WriteWait`), and the tests run it and the
  listener's timeout at 200ms and watch six of them, so a stream that
  renewed only at its start fails; a phone that stops reading ends its
  stream within the wait, with no listener timeout behind it (bounded,
  B8).

### Review fixes (B1–B8)

- **B1–B3, no batching: one action, one request, one undo.** The batches
  A1 brought were broken three ways: past 500 ids the desk's thread-only
  form met the phone's refusal of threads and sent no ids at all; a
  failed middle batch left mail changed while the page said only that it
  failed, and taking back a read batch marked unread mail read; and a
  merged undo could push its own first id, and the desk's history, off
  the server's 20-entry ring, say "Undid" over a failure, and reconcile
  only the first answer. A thread or a selection of more than 500
  rendered messages is too rare to carry that, so batching is gone. On
  the phone a write is one request with the ids its page rendered and
  one undo id; past 500 the page sends nothing and says "Too many
  messages for the phone: do this at the desk." The arguments come from
  one function for the list row and the thread page (`triage.js`
  `writeArgs`, `phoneTag`), tested from both at 500 and 501.
- **B4, a row's unstar clears the thread.** A row's matched ids are only
  what its search matched, so unstar from a search matching one of two
  flagged messages cleared one, and the row's star with it. On the phone
  a row's unstar names the row's `data-thread-ids`, every message it
  stands for.
- **B5, reconnects don't starve a download's refreshes.** Every hello
  reset the clock, and a first download's progress doesn't move the view
  generation, so a page reconnecting every 15 seconds kept its first list
  for the whole download. Only the document's first hello sets the clock
  without refreshing; a later hello is an `account` event like any
  other, and the refresh deadline holds across reconnects.
- **B6, a held-off sync says so.** Counting held-off accounts as accepted
  made the page record a sync that hadn't happened (a return at 59
  seconds suppressed one at 61 the server would have taken), left R's
  Checking… up with nothing coming, and made Retry silently do nothing.
  The phone's `/sync` answer names the accounts it queued and, with none,
  `wait`, the seconds until one may be; `/accounts/{a}/pull` answers
  `queued` and `wait` likewise. The page counts a sync only when one was
  queued, asks again after `wait`, ends Checking… for what wasn't queued,
  and says "Synced a moment ago. Again in N seconds." for R or Retry held
  off. The desk's answers are unchanged.
- **B7, a page loaded hidden waits to be shown.** `resume.js` started as
  if showing, so a page loaded in the background took its hello, refreshed
  and synced before it was ever seen, and then didn't reconnect when
  first shown. It starts from `document.hidden`, and a hidden page opens
  its stream when it is first shown.
- **B8, the stall test has an upper bound.** HTTP/2 must end within a
  second of the deadline. HTTP/1.1 is allowed five seconds more: on the
  failed write net/http closes the connection, and crypto/tls's Close
  sends close_notify under a fixed five-second deadline of its own, which
  a socket the phone stopped reading waits out. A stalled HTTP/1.1 stream
  therefore holds its handler up to 35 seconds in production. The test
  also pins `NewHub`'s defaults (a 30-second write wait, a 25-second
  heartbeat) before it shortens them.

## As built: step 3c, touch

The phone's page gets controls that aren't keys. Everything is on the
phone's page only: markup under `{{if .Phone}}` (base.html), styles under
`body[data-phone]` (app.css), the script `touch.js`, which only the
phone's page loads, and app.js's wiring behind `touch`, which is null on
the desk. The desk's pages are byte for byte what they were
(`TestHarnessThreadPage` regenerates both desk harness pages unchanged),
and `scripts/screenshot` at 1400x900 and 700x900 gives the same pixels
before and after. No route, policy, CSP or server rule changed; the one
Go addition is `Page.Here`, the view the bar names.

- **The bar** (`#bar`, topmost; a list's went on 2026-12-22 for the
  shell's navigation row, floating controls and pull,
  docs/phone-local.md "As built: the online lists' top"): on a list, the view's station icon and
  name, which opens the views; on a thread, Back. Then the sync line
  (what the tube's foot says on the desk: Checking…, stale, a failing
  account; nothing while fresh; a tap opens the sync details), Search
  and Sync.
  Sync is R: one `POST /sync`, and the phone's answer as 3b made it
  ("Synced a moment ago. Again in N seconds."). The first pull's Retry
  is the accounts strip's own button, 44px here.
- **No tube, no key bar.** The tube is hidden; the views are a sheet
  (`#views`) of the same stations, icons and Later's count, by touch.
  Search is a sheet (`#find`) with a GET form to `/search`, its field
  16px so iOS doesn't zoom. `/` with a hardware keyboard opens it too.
  The key bar's keys are hidden; its status line is the toast.
- **Rows** (the shell's since 2026-12-22, docs/phone-local.md "As built:
  the online lists' rows and swipe") were two lines: the senders, the count and the date, then the
  subject, wrapping to two lines before it was cut; 44px at least, star,
  unread weight and the attention accent as on the desk. A tap opens the
  thread as a click did.
- **Press and hold** (`touch.js` `hold`, `Press`): pointer events, a 500ms
  timer, ended by a move past 10px, a `pointercancel` (the browser took
  the touch for a scroll), any scroll, a lift or a second finger anywhere
  on the page. The
  click a hold's lift may make is swallowed (800ms), so a hold never
  opens the row. Rows set `-webkit-touch-callout: none` and
  `user-select: none`, and `contextmenu` on a row is cancelled. The sheet
  (`#sheet`, a modal dialog, focus moved in and given back) names the
  subject and offers archive, trash, star or unstar, mark read or
  unread, spam, and Attention… on a sorted row (`rowActions`): only what
  the phone may send from that view (`triage.js` `skip`), so Trash and
  Spam offer star and unread alone. Each runs the function its key runs
  (`listRemove`, `listToggle`, `attnChoose`), so it sends exactly what
  the key would: the row's rendered ids, one request, nothing past 500
  ("Too many messages for the phone: do this at the desk."). Attention…
  opens attn.js's chooser, preview and rule step included. Each row also
  has an Actions button, never drawn, named for its subject, that opens
  the same sheet: VoiceOver and a keyboard reach a row's actions without
  a hold.
- **Sheets act on a press made on them.** The finger still down from a
  hold lifts over the sheet; a click whose press didn't go down on the
  sheet after it opened picks nothing and closes nothing (`armed`). A
  tap on the backdrop closes it. Picks run at the tap, not on the
  dialog's `close` event, which comes a task later.
- **The toast** sits above the home indicator (and the strip): "Archived:
  subject", with Undo. The button's hit area covers the whole toast, so a
  tap anywhere on it undoes, by the undo id alone (`action=undo&id=…`),
  and the one it names: never a later action's. It stays 10 seconds. An
  archive from a thread carries its toast, Undo and all, to the list it
  returns to, for the time it has left. Mark read has no undo: the server
  gives `read` none, as with read-on-open.
- **The thread** has a strip along the bottom (`#strip`): Archive, Trash,
  Star or Unstar, Unread, More (Spam, Attention…), 52px tall. Docs said
  the thread page already repeated its actions in a strip; it didn't, so
  this is new, and the phone's only. Its words are icons now, each word
  the button's name, and Attention… left More for the thread's level
  (docs/inbox.md "3. Icons on the phone"). Unread marks the message the cursor
  is on, as U does. Star says Star or Unstar as the thread is drawn, and
  a press sends what it said. Back is a real link: to the list the
  thread was opened from by `history.back()`, so the list comes back
  where it was scrolled (and initList's restored cursor scrolls it into
  view if the page was reloaded instead), else to the last list viewed.
  Since 2026-12-19 the strip is four, More, Archive, Trash, Reply, and
  Star, Unread and Attention… are More's (docs/phone-native.md "The
  strip, for the thumb").
- **Not here:** compose, reply, send and unsubscribe show no entry;
  selection, notifications, the service worker and the manifest wait for
  their steps.

### The status bar and the safe areas

`viewport-fit=cover` (the phone's viewport meta only) runs the page edge
to edge, and whatever is topmost or bottommost pads itself by
`env(safe-area-inset-*)`: the bar's top padding is the status bar's band,
the strip, toast and sheets clear the home indicator, the search sheet
drops below the status bar, and centred dialogs (the chooser, sync
details) are held inside both insets.

The band behind the status bar is opaque, the bar's own background,
rather than letting the list scroll under it. Under iOS 26's glass the
status bar blurs and distorts whatever is beneath it, and text scrolled
there is unreadable; an opaque band costs nothing, since the bar is there
anyway, and the clock always sits on one colour. (A list's bar has been
the shell's navigation row since 2026-12-22, the band a box of its own
over it.) The bar is sticky, so
scrolled content passes under the bar and its band, never under the
glass alone.

`apple-mobile-web-app-status-bar-style` is `default`. With
`black-translucent` the page is drawn under the status bar, as wanted,
but its text is white, which on the light theme's band would vanish.
`default` keeps dark-on-light (and light-on-dark where iOS follows the
appearance), and the page is safe either way it is laid out: if iOS
keeps the page below the bar, `env(safe-area-inset-top)` is 0 and
nothing moves; if it draws the page under the bar, as the owner saw, the
inset is the bar's height and the band fills it. On a cold launch of the
Home Screen app (iOS 26, 2026-12-20) the page starts below the bar: the
empty mark centred on the page sat lower than the launch image's, and
measured from the page's bottom it lines up ("As built: launch").

The band is not all iOS 26 blurs: its glass reaches a little below the
status bar, and the shell's large title, starting at the inset, had its
top blurred on the owner's iPhone (2026-12-21). The shell first took iOS's
large-title navigation bar: a 44px row under the inset, clear at rest
and opaque with the small title once scrolled, and the large title
below it, so the title clears that edge by the row
(docs/phone-local.md "As built: the navigation row").

The blur is iOS 26's scroll edge effect, and no CSS property or meta tag
turns it off. WebKit leaves it out, filling the status bar with a solid
colour, when the page has an edge to take a colour from
(`LocalFrameView::fixedContainerEdges`, `_shouldHideTopScrollPocket`,
read in WebKit's main, 2026-12-21): what a hit test finds 4px down the
middle of the top edge, up to its first fixed or sticky box, as wide as
the screen, over 10px tall, with a `background-color` of its own (read
from the style, not the pixels) and no `backdrop-filter`. The band above
can't be that box where the page starts below the bar, since the inset
is 0 there and so is its height, and the row was clear. So the shell has
an empty 12px strip over both (`#edge`) that declares `--bg` with
`background-clip: text`, which paints nothing. Not on the row itself:
the clip paints through the small title's letters, though it is at
opacity 0. Reported to work on iOS 26 and 27 by others
(https://github.com/rexdotsh/ios-pwa-top-blur), and the owner's iPhone
showed the shell's top sharp with it (2026-12-21), so the large title
took the row's 44px back and starts at the inset.

The online pages had no such strip, and the owner's iPhone showed the
blur on Later (2026-12-22), whose sticky, opaque `#bar` ought to have
been an edge by the rules above; why it wasn't isn't known. They carry
`#edge` too (base.html, app.css), in the ground each page has: `--bg`,
or `--group` on a thread. The owner's iPhone showed the blur gone there
too (2026-12-22).

The blur came back on a return (2026-12-23): the Home Screen app brought
to the front again showed it over the title, and a force close and a
launch cleared it. The page is the same either way (`#edge` is the top
box on every phone page, at rest and scrolled, at either inset), so what
differs is WebKit's UI process. Read in its main, 2026-12-23: the blur
is hidden only while WebKit's colour strip over the status bar shows
(`_shouldHideTopScrollPocket`, `_hasVisibleColorExtensionView`); the
strip is taken away whenever the top obscured inset is 0
(`_updateFixedColorExtensionViews`, which a change of insets runs by
itself); and a strip put back inside its own 100ms fade never says it
appeared (`WKColorExtensionView _updateColor:visible:` calls
`colorExtensionViewDidAppear` only for a view already hidden), so the
blur stays on over a strip that shows. That a return does this on the
iPhone is inferred from that, not seen. An edge of another colour is the
one thing a page can send that has WebKit decide again
(`_updateFixedContainerEdges:` ends in `_updateHiddenScrollPocketEdges`,
and returns early for the same edges; a repaint of a fixed layer is what
has the edge read again), so on each return touch.js (`nudging`) marks
the root `data-edge` for 600ms: `#edge` takes a ground 1% off the
page's, then its own. Two changes, since the first may arrive before
the return's own layout has finished. Not its alpha: that is clamped to
1 before the edges are compared. The owner's iPhone showed no blur on
its first returns with it (2026-12-23).

None of this is seen in Chromium or WebKitGTK: neither draws iOS's status
bar or its glass. Chromium's inset emulation
(`Emulation.setSafeAreaInsetsOverride`, 59px top, 34px bottom, what
`scripts/phoneshot` sets) shows the layout honouring the insets, not how
iOS paints over them.

### Checked, and how

- **The corpus** (`page-phone-*`, both engines; `callout` skipped in
  both, below, and the review fixes' cases listed with them): `hold` (a hold
  opens the sheet and not the row, the hold's own lift picks nothing,
  Archive posts the row's whole thread by id and never `thread`, the
  toast names the subject and no key, a press lifted early opens the
  row), `scroll` (a moving finger, and a scroll under a still one, open
  nothing; a tap on the backdrop closes the sheet), `toast-undo` (the
  point under the toast's text undoes, by id only), `hold-501` (nothing
  posted, the sentence said), `attention` (the chooser from the sheet,
  a tapped level writes the row's ids), `sync` (one `POST /sync`, the
  held-off sentence; search opens on a 16px field), `back` (no list
  behind: the link to the last list; one behind: `history.back()`; the
  strip's Star posts the page's ids). They run on `app-phone-list.html`
  and `app-phone-thread.html`, the real templates with `Page.Phone`. A
  finger is `PointerEvent`s of type touch and the click its lift makes,
  dispatched; WebKitGTK constructs them as Chromium does, so nothing is
  Chromium-only. What isn't checked by either: real touch input's event
  order on iOS, and `-webkit-touch-callout`: neither engine implements
  it, so `page-phone-callout` runs only where `CSS.supports` says one
  does, and is recorded skipped in both inventories (run.sh), never
  passed.
- **`node --test web/touch.test.js`:** the press (slop, cancel, second
  finger, the click guard), what a sheet offers per view, the toast's
  words.
- **`scripts/phoneshot`** renders the phone's pages on the fixture at
  phone sizes in headless Chromium: 3x, mobile, touch emulation, iOS's
  insets, light or dark. Its server is `TestPhonePreview`, the phone
  listener's handler behind a stand-in guard over TLS on a random
  loopback port, attention on for personal; never the real listener or
  real mail.

### On the iPhone (owner's checks)

1. The top of the inbox, of a thread, and of the inbox while scrolling:
   nothing of pneu's under the status bar, the band one colour with the
   bar, the clock readable in light and dark.
2. The bottom: the strip, the toast and a sheet clear the home
   indicator; the toast's Undo is reachable with a thumb.
3. Hold a row: the sheet opens after about half a second, no callout,
   no text selected, no magnifier, and the row doesn't open on release.
   Scroll the list starting on a row: no sheet.
4. Tap outside a sheet: it closes. Tap Archive: the toast names it;
   tap the toast's text: the thread comes back.
5. Attention… from a sheet on a sorted row: the chooser, a level, the
   rule step from "This sender, always…".
6. Back from a thread opened from Later, scrolled down: Later, where it
   was. Open the same thread again from a link or the Home Screen: Back
   goes to the last list, and doesn't step back through history.
7. Search: the field takes focus with the keyboard up and the page
   doesn't zoom. Sync: Checking…, then the age; again at once: the
   held-off sentence.
8. VoiceOver on: swipe to a row's Actions, double-tap: the row's sheet.
9. Archive from a thread: the list's toast offers Undo until ten
   seconds after the archive, then goes.

### Review fixes (G1–G9)

- **G1, a toast undoes what it names.** The toast's Undo popped the
  stack when its turn in the queue came, so a later action finished in
  between was what it took back. The phone's toast carries the undo id
  of its action and takes that entry alone (`triage.js` `take`); gone,
  it does nothing and says so, never another entry. The desk's `z`, and
  its toast's button, keep newest-first.
- **G2, the strip does what it says.** Star chose star or unstar when
  its request ran, so two presses on a visible Star starred and
  unstarred. A press now sends the verb its button showed, on the ids
  the page showed then; the strip is redrawn after a refetch, whether it
  patched the thread or replaced it, and a refetched copy of the thread
  gets the answer too. Unread doesn't have the shape: it is always
  unread, on the cursor message.
- **G3, Back trusts only this history entry.** The list's tap leaves a
  note in the tab ({list, thread, at}); the thread page claims it as it
  loads, once, within 30 seconds, for its own path, into
  `history.state.fromList`, and deletes it. Only that state sends Back
  through `history.back()`, so a reload keeps it and a later visit to
  the same thread (a link, the Home Screen, after the pairing page)
  doesn't. Every list URL a link or a history step is made of passes
  `tri.listURL`, which now refuses a backslash or control character
  in the path (a parser drops a tab and reads `\` as `/`; H6 narrowed
  this from anywhere, which cost a search its text) and requires the
  string to resolve to its own origin and an index path; the desk's
  remembered list (`from`) goes through it too. The resolve check is
  belt and braces: no string that passes the others reaches it with
  another origin, so no test can tell it is there.
- **G4, a refresh waits for the finger.** A change from elsewhere
  reloaded the phone's list under an open search (losing what was
  typed), the views, the chooser or a row's sheet. The reload, or the
  split's refresh, now waits while any of them is open and runs once it
  closes, after the two seconds a key gets, so a pick's write goes out
  first. A row's sheet keeps the row's account and ids from the hold,
  and the list isn't drawn again under it, so it acts on what was held;
  if the row has gone all the same, the pick does nothing and says "The
  list changed: nothing done". (Kept over the list as it was, rather
  than closed with a line: nothing is lost that way.)
- **G5, a handed-over Undo keeps its button and its time.** The thread
  page handed the list a flag and the list's reload carried only text,
  so a reloaded toast said Undo with nothing to tap, and the handoff
  lapsed after four seconds against the promised ten. What is carried is
  the text, the undo id and an absolute expiry; the list restores the
  button for the time left, says nothing once it is up, hides a toast
  whose time ran out while the page slept (on `pageshow` and on
  becoming visible), and a tap after it says "Too late to undo".
- **G6, the screenshot driver attaches only to its own browser.**
  `scripts/phoneshot.mjs` guessed a DevTools port and took the first
  page answering there. It now launches with `--remote-debugging-port=0`,
  reads the port from `DevToolsActivePort` in its own new profile, and
  fails when Chromium exits before or during the run.
  `scripts/screenshot.mjs` has the same shape and is left for its own
  change.
- **G7, a row's actions without a hold.** An assistive click on a row
  opened the thread, so whoever can only click couldn't reach its
  actions. Each phone row has an Actions button (above).
- **G8, a second finger anywhere ends a hold.** Only the list was
  watched; a finger on the bar left the hold to fire. While a hold is
  pending the document is watched in the capture phase (and window for
  scrolls), and both listeners go when it ends.
- **G9, the corpus records what it can't check.** The callout check
  passed where the property doesn't exist; it is `page-phone-callout`
  now, skipped and pinned in both engines' inventories. Movement and
  `pointercancel` are tested apart, so neither masks the other.

The corpus adds `undo-order` (A archived, B held unanswered, A's toast
tapped, B released: the undo is A's), `strip-star`, `back` (claimed
provenance), `back-direct` (a stale note and a backslash list: a plain
link, no history step), `back-hostile` (a backslash list in the note and
in the state), `handoff` (past four seconds the list's toast undoes by
its id; once its time is up, nothing), `refresh-search`,
`refresh-sheet` and `acts`. A frame's wall clock in Chromium's virtual
time jumps tens of seconds while one of its requests is held
unanswered, so `undo-order` holds the frame's clock still, and run.sh's
virtual budget is 2400 seconds (it costs no wall time).

### Review fixes (H1–H7)

- **H1, no reload under a finger.** Two reloads skipped the wait G4
  added: a hello saying the tube's stations moved, and an Undo from a
  thread's toast landing after Search was opened. Every reload of the
  phone's page but the user's own navigation (Back and forward) now goes
  through `phoneReload`: what it has to say is said at once, and the page
  reloads, carrying the toast with its Undo for the time left, once no
  sheet, search or chooser is open and writes have been quiet two
  seconds.
- **H2, a refresh in flight rechecks.** The split's refresh checked for a
  sheet before fetching but not before putting the answer in; a sheet
  opened meanwhile now defers it too. A phone wide enough to split (none
  at phone widths) is the only one that refreshes in place, so the corpus
  doesn't reach this one.
- **H3, Tab is the browser's on the phone.** Tab was the desk's pane
  switch, which on a narrow list opens the selected thread, so a
  keyboard never reached a row's Actions. The phone's page leaves Tab
  alone.
- **H4, an Undo that storage refused still works.** The page keeps its
  own entries in memory as well (bounded as the stack is), so the toast's
  Undo on the page that did it works when the tab refused to store them.
  A thread's action whose toast the tab won't keep for the list stays on
  the thread and says it there, Undo and all; Back is the way on.
- **H5, Changed elsewhere keeps the toast's deadline.** It started ten
  fresh seconds; it now shows for what is left, or the toast goes at once.
- **H6, a search keeps its own text (the desk too).** G3's refusal of a
  backslash or control character anywhere turned a search for `a\b`
  (a pasted URL keeps the backslash in `location.search`) into the inbox
  on the way back. The refusal is the path's alone; the query is the
  search's text, and the whole must still resolve to its own origin and
  an index path. The path refusal, like the origin check, is belt and
  braces: the path must be one of the index paths exactly, which no
  backslash or control character is.
- **H7, the tests that couldn't fail.** Back is tested from the note a
  real row tap leaves (`back-tapped`), and the strip's ids change between
  the presses and their requests (`strip-star`).

Cases: `hello-stations`, `tab`, `no-storage-list`, `no-storage-thread`,
`conflict-late`, `conflict-left` (the toast's time read off the timer it
sets: the frame's clock runs in coarse steps) and `back-tapped`.


## As built: step 4

`internal/webpush`, against its fake, and nothing else: no route, control
command, worker script, ledger or `subs.json` yet, and the daemon doesn't
import it. It is everything one send to one subscription needs.

- **`ParseSubscription(endpoint, p256dh, auth)`** is the SSRF wall's
  first half. The endpoint is read by hand and then must read back the
  same through `net/url`: at most 2,048 bytes of printable ASCII, exactly
  `https://`, a host exactly on the list, then a path of RFC 3986
  unreserved characters in non-empty segments, none `.` or `..`. No
  userinfo, no port, no query (an empty `?` included), no fragment, no
  percent-encoding. The request is built from the host constant and that
  path, never from what a parser made of the input. `p256dh` is 65 bytes
  and an uncompressed P-256 point (`ecdh.P256().NewPublicKey`), `auth`
  16 bytes, each unpadded base64url in its canonical form (the
  alphabet is checked by hand first, because Go's decoder skips CR and
  LF). A `Subscription` has unexported fields, so only the parser makes
  one, and the zero value is refused. It prints as its host alone.
- **The dialer** is the second half. It resolves the push host and
  refuses the whole dial if any answer isn't public: loopback, RFC 1918,
  link-local, multicast, unspecified, `100.64.0.0/10` (the tailnet and
  its resolver), the documentation, benchmarking and reserved blocks,
  and in IPv6 anything outside `2000::/3` plus 6to4, Teredo, NAT64 and
  the documentation prefixes, which embed or translate to an IPv4
  address that could be private. A mapped address is judged as the IPv4
  address it is. It then connects only to the addresses it checked, port
  443 (pinned: nothing resolves between the check and the connect), and
  the socket's `Control` checks the address once more before connect.
  It refuses a dial for anything but a listed host on 443.
- **Encryption** is RFC 8291 over one RFC 8188 record, with a fresh
  sender key and salt each time. Every record is padded to the same
  3,072 bytes (`Padded`: payload, the `0x02` delimiter, zeros), so every
  body is 3,174 bytes (`BodySize`) and the largest payload 3,071
  (`MaxPayload`); `rs` is 4,096.
- **VAPID:** `Authorization: vapid t=<JWT>, k=<key>`, the JWT's header
  `{"typ":"JWT","alg":"ES256"}`, claims exactly `aud` (the endpoint's
  origin), `exp` (12 hours from the client's clock; the bound is 24) and
  `sub` (`Options.Contact`: an https URL with a host name and no port,
  or `mailto:` one plain address, judged as its escapes decode: no
  control, space or non-ASCII byte, so `ops%0A@example.com` is refused;
  from config, refused otherwise), signed
  fresh on every send as raw `R || S`.
- **The send** is one POST: `TTL` (default and most an hour, whole
  seconds), `Urgency` (default `high`), `Topic` if given,
  `Content-Encoding: aes128gcm`, `User-Agent: pneu`, no
  `Accept-Encoding`. The send owns its connection (below): one
  connection and one `http.Transport` made for it, the transport's
  `RoundTrip` called directly (an `http.Client` would parse a redirect's
  `Location` and fail a malformed one as a network error): no redirects,
  no proxy, normal certificate checks, ten seconds from start to status,
  response headers capped at 16 KiB. The answer's body is never read,
  only closed, after the socket. One `Send` puts the body on the wire at
  most once (below). The ten seconds and the TTL budget both start at
  `Send`'s entry, so the record's sealing is inside them. 201 is
  accepted; everything else is `*webpush.Error{Op, Code, After}`: `gone`
  (404, 410), `too-large` (413), `rate-limited` (429), `unavailable`
  (5xx), `unauthorized` (401, 403), `bad-request` (400), `redirect` (any
  3xx, never followed), `network`, `address`, `unknown` (any other
  status, another 2xx included); before the network, `subscription` and
  `message`. (Since step 5b's review, P2: `not-sent`, no answer with not
  a byte written to the connection, is told apart from `network`, no
  answer once the request began to go out.) `After` is `Retry-After` on a 429 or 5xx:
  delay-seconds, every digit read with saturating arithmetic (leading
  zeros are zeros; the header's bound is the transport's), or an HTTP
  date against the clock at the answer, never the signing time; clamped
  to what is left of this message's TTL, the time since the send's start
  read on the monotonic clock (a wall clock stepping back can't add to
  it, and a reading that goes backwards counts as none), so a
  ten-second message never comes back with more than ten seconds. The
  service's words never are. A caller's own cancel comes back as
  `ctx.Err()`, so a revocation joining its sends can tell it from a
  failure.
- **The key:** `LoadOrCreateKey(dir)` keeps `vapid.pem` in the phone
  directory with the peer key's rules (`peer.PrepareDir`: exactly 0700
  and ours, no symlink; the file regular, ours, exactly 0600, read
  `O_NOFOLLOW` and `O_NONBLOCK`, at most 4 KiB, one PKCS #8 P-256 PEM
  block with nothing else, and its DER exactly what `MarshalPEM` writes:
  `x509.ParsePKCS8PrivateKey` ignores bytes after its ASN.1 objects, outer
  and inner, so the parsed key is re-encoded and compared). A new key is
  written to a temp file, fsynced, linked into place and the directory
  fsynced. It is never replaced: a file it can't read is an error, not a
  new key, since every subscription is made under it. A crash between
  the temp file and its removal would leave a copy of the key behind, so
  every load first removes stale temp files: the names read from the
  directory, matched by the `.vapid-` prefix literally (a glob would
  read the directory's own name as a pattern: `phone[1]` would search
  `phone1`), each removed only if `Lstat` says it is a regular file of
  ours. Cleanup and creation are one critical section under an flock on
  `vapid.lock` beside the key (made 0600, never replaced), so one
  process's cleanup can't take another's temp file mid-write and
  concurrent first runs end with one key. The directory is opened once,
  as an `os.Root`, after `peer.PrepareDir`: it must be the directory
  `Lstat` saw (`os.OpenRoot` follows a final symlink, so a swap shows as
  another file), 0700 and ours by that descriptor. Everything after is
  relative to it: the lock, the listing, the temp file (a random name,
  `O_CREATE|O_EXCL`, which a Root never follows), the link, the
  removals, the directory's fsync and the read. A directory renamed or
  replaced while the load waits for the lock changes nothing it does
  (`TestLoadOrCreateKey`: the path swapped for a directory holding
  another key and another's temp file while the lock is held; the key
  lands in the directory that was checked, the other untouched). A Root
  follows a symlink that stays inside it, so each named file is
  `Lstat`ed before its open and after it, the second naming the file
  the descriptor has (regular, ours, exactly 0600), and opened
  `O_NONBLOCK`. Stale-file
  removal rather than an unnamed `O_TMPFILE` linked in through
  `/proc/self/fd`, because it is portable across filesystems and needs
  no raw `linkat`. `peer.ReadPrivate` and the peer key's load open
  with `O_NONBLOCK` now, so a FIFO in any of these files' place is
  refused at once instead of hanging the start.
  `Key.PublicKey()` is the page's `applicationServerKey`,
  `Key.Fingerprint()` what `subs.json` will record. The zero `Key` (or a
  nil one) gives `""` for both and for `Topic`, and an error from
  `MarshalPEM` and from signing; `New` refuses it.
- **`webpushtest`** (the design said `pushtest`; renamed because nothing
  of Web Push is called "push" alone) is a TLS server answering as an
  allowed host from a CA of its own. A client reaches it only through
  `internal/webpush/internal/testhook`, which Go's internal rule keeps to
  this package's tree: it replaces the resolver, the connect after the
  address check, the TLS roots, and the clock a send's elapsed time is
  read on (the fake's own when the test leaves `Now` to it, so `Advance`
  moves both; the real monotonic clock when a test passes its own
  `Now`). The host list and the address check
  are not hooks; the fake answers at an address that passes the real
  check. It decrypts with the subscription's private key in a decryptor
  written apart from the encryptor, verifies the token (signature as raw
  `R || S` under `k`, the exact claims, `aud` the request's origin, `exp`
  ahead of its clock by at most 24 hours, `sub` an https URL with a
  host or `mailto:` an address, `k` the key the subscription was made
  under and not the body's key id, which RFC 8292 wants distinct),
  records each request, and injects any status, `Retry-After`,
  `Location`, a body that never ends, a dropped answer or a stall. A raw
  listener beside it does what net/http's server won't on demand: an
  HTTP/2 `REFUSED_STREAM` or `GOAWAY` for every stream; HTTP/1.1 with
  unsolicited bytes quoting the request's path after the answer, or an
  answer sent with TLS 1.2's last flight, before any request; a TLS
  handshake that starts late; and HTTP/2 over an in-memory pipe that
  answers with data and then reads nothing (`SetMode`, `RawStreams`,
  `OpenConns`, which counts the fake's open connections on both
  listeners). Its own checks are tested against
  hand-built requests (`TestFakeChecks`), so the oracle can't quietly
  pass everything.

Decided here, where the design was silent or is read differently:

- **Send sends once.** The design's 401/403 "mint a new token and try
  once more" and the 429/5xx retries until the TTL belong to the sender
  in step 5, which has the ledger, the generation to check and the
  cancellation a removal joins. A token is minted fresh on every send, so
  the retry after a 401 is only another `Send`.
- **The Topic key is derived from the VAPID key** (HKDF-SHA-256, its own
  label), not a second secret file. A new VAPID key already makes every
  subscription dead, so topics changing with it costs nothing. The
  alternative is a `topic.key` beside `vapid.pem` with the same rules,
  and `vapid.pem` doing nothing but sign, as the design's State says.
  `Key.Topic(account, thread)` is HMAC-SHA-256 over both, length-prefixed,
  cut to 24 bytes: 32 base64url characters.
- **The padded size** is 3,072 bytes of the 3,993 a 4,096-byte body
  allows, leaving room should a service count differently. Step 5 must
  bound its payload (sender, subject, path, count) to `MaxPayload`; a
  longer one is refused, never cut here.
- **`:443` in an endpoint is refused,** though the design allowed it:
  accepting it means stripping it for `aud`, and a browser's endpoint
  has no reason to carry it.
- **Only 201 is accepted.** Another 2xx is `unknown`, which a retry
  turns into a possible second delivery that the notification's `tag`
  replaces on the device.
- **The contact has no default here.** `Options.Contact` is required;
  the decision is the project's URL, which step 5's config names.
- **Nothing prints a secret, whatever the verb.** `Key`, `Subscription`
  and the fake's `Sub`, `Request` and `Fake` implement `fmt.Formatter`
  on the value (so pointers too): `%d` or `%x` would otherwise walk the
  fields. fmt calls no method on an unexported field, though, so a `Key`
  or `Subscription` held in one is printed by reflection. A pointer
  there prints as an address, except under a verb a pointer doesn't
  take (`%s`, `%q`): fmt then prints the value again with `%v` as if at
  the top level (`badVerb`), where a pointer to a struct shows the
  struct. So each keeps its parts behind an unexported pointer to a
  pointer, an address under every verb, and `encoding/json` sees no
  field. The fake's `Sub` and `Request` marshal to JSON as their
  redacted string; their exported fields still print through another
  type's unexported field, which holds only invented test values.
- **One request stream per `Send`, by a guarded `GetBody` and one
  connection.** Go's
  transport takes a request again through `GetBody` (HTTP/2 after a
  `REFUSED_STREAM` or a `GOAWAY`; either protocol when a fresh pooled
  connection turned out unusable). Review asked for `GetBody` cleared.
  Cleared, concurrent sends that lose a race for a new HTTP/2 connection
  fail before writing a byte ("cannot rewind body after connection
  loss", seen in `TestConcurrentSends`). So `GetBody` hands the body over
  only while the request's headers haven't been written
  (`httptrace.WroteHeaders`); after that it refuses and the send fails.
  A request whose headers were never written was never sent, so its
  retry is the first transmission, not a replay. And the send's
  transport has its one connection and no other (`errOneConn`), so a
  retry that needs a new one fails.
- **Each send owns its connection.** A transport that dials for itself
  has three ways to outlast or leak past a send, read in the Go 1.27
  sources: it starts an HTTP/1 connection's read loop before it counts
  the request it will send, so bytes the far side sends first reach its
  idle-connection check, which logs them quoted
  (`persistConn.readLoopPeekFailLocked`); it detaches a dial from the
  request's cancellation (`context.WithoutCancel`, so a later request
  may use it), so a send that gave up mid-handshake can leave a pooled
  connection nothing was ever sent on; and closing an HTTP/2 body with
  data buffered takes the connection's write lock and flushes flow
  control before it looks at any context, which a stalled socket holds.
  So `Send` dials (the address check as before) and runs the TLS
  handshake itself, both inside its deadline, sets that deadline on the
  socket, and gives a transport made for this one request a
  `DialTLSContext` that yields that connection once. net/http reads the
  negotiated protocol from the connection's `ConnectionState()`, so
  HTTP/2 is kept (the wrapper needn't be a `*tls.Conn`: Go 1.27's
  bundled HTTP/2 takes any `net.Conn`). The wrapper reads nothing until
  the first write has begun (by then the transport counts an answer, so
  early bytes are read as the answer, never logged), makes the
  transport's own deadline calls no-ops (nothing extends the send's), and
  closes the socket without TLS's close_notify, whose write takes a
  five-second deadline of its own. `Send` closes the socket once it has
  the status and headers, before the body, and on every other path. The
  cost is a TCP and TLS handshake and a transport per send, a few round
  trips and a few milliseconds of CPU, at a handful of sends an hour.
  The handshake offers what the transport will speak: the transport is
  made first and initialized (`CloseIdleConnections` runs its
  once-only protocol setup, Go 1.27 transport.go 949), and h2 is
  offered only if that set `TLSNextProto["h2"]`, which
  `GODEBUG=http2client=0` prevents (setup returns early, line 441); a
  protocol it didn't offer is refused fixedly, though `crypto/tls`
  already refuses one (handshake_client.go 1026).
- **A 201 counts once the body is out.** `RoundTrip` returns at the
  answer's headers, and a service may answer before it has the body
  (an HTTP/2 peer withholding credit, an HTTP/1 peer answering early),
  so closing the socket then could cut the upload short and still say
  accepted. `Send` waits, within the same deadline, until the body is
  written and flushed to the socket; if that isn't known in time, or a
  write failed, the result is `network` (nothing says the service has
  the message; a retry may deliver it twice, which the notification's
  `tag` replaces). The signal differs by protocol, read in the Go 1.27
  sources. HTTP/2: httptrace's `WroteRequest` with no error, fired after
  `writeRequestBody` returns, which flushes every DATA frame
  (internal/http2/transport.go 1745–1766, 1351–1366); a body cut short
  fires it with an error. HTTP/1: not `WroteRequest`, which
  `Request.write` fires in a defer (request.go 597) before the write
  loop's final flush (transport.go 2853); instead the connection watches
  the plaintext the transport writes, above TLS, and the body (last in
  a request with a Content-Length, 3,174 random bytes) is out when a
  completed write leaves the stream ending in exactly its bytes. The
  fake's HTTP/1 mode answers 201 the moment the handshake is done and
  never reads; its HTTP/2 mode grants no credit and answers each HEADERS
  at once. Go's client applies a zero credit only if its reader wins a
  race with its writer (`processSettings` takes the write lock the
  HEADERS write holds, and a 3 KiB body fits the default window), so
  that test holds each send to its outcome (body withheld: `network`;
  body read before the 201 counted: accepted), and
  `TestAcceptedOnlyOnceSent` drives each HTTP/2 ordering through the
  trace deterministically.
- **What net/http can still log on its own, for this client:** read in
  the Go 1.27 sources. `http.Client`'s one `log.Printf` (a RoundTripper
  returning both a response and an error) is out of the path, since
  `RoundTrip` is called directly. The HTTP/1 transport's one is the idle
  channel's, above, which the read gate keeps from ever seeing a byte:
  before the first write nothing is read, and after the answer the
  connection closes (`DisableKeepAlives`). The HTTP/2 client's
  unconditional lines (a frame before SETTINGS, an unhandled frame
  type, DATA out of place, an unsolicited DATA frame) name Go types and
  fixed text, nothing the far side chose. Everything else in the HTTP/2
  client logs only under `GODEBUG=http2debug=1` or `2`, which prints
  header values, `:path` and `authorization` included: an operator's
  own act, and the one known way a capability reaches a log. Don't set
  it on a server with phones.
  `crypto/tls` and `net` don't log.

Verified: RFC 8291's example (section 5, appendix A), reproduced byte for
byte with its sender key and salt injected and no padding: the public
keys from its private keys, `ecdh_secret`, `PRK_key`, `key_info`, `IKM`,
`PRK`, `cek_info`, `CEK`, `nonce_info`, `NONCE`, the header, the
ciphertext, the whole message, and the record opening to its padded
plaintext. The values were written from the RFC as recalled; that they
chain through ECDH, two HKDFs and a GCM tag that opens said the recall
was exact, and review then checked every one against the published
RFC. The token is verified with `crypto/ecdsa` (and refused as ASN.1),
and the address and endpoint checks each have a hostile table, a case
per refusal. Mutation runs killed: the host list
(any host, and the parse's check alone), the address check (off, no
CGNAT, no unmapping, the dialer's check alone, `Control` alone),
redirects followed, a proxy from the environment, the delimiter as
`0x01`, non-zero padding, no padding, `exp` at 48 hours and in the past,
`aud` as the whole endpoint and with `:443`, an ASN.1 signature, reading
the body, any 2xx accepted, non-strict base64, the TTL and payload caps,
and in the fake each of `exp`'s bounds, `aud`, the signature and the
delimiter. One survived by design: dropping `parseEndpoint`'s `Port()`
check, which the exact host match already covers. Review fixes (J1–J8)
added mutations, each killed: keep-alives on (`TestNothingLogged`, a
captured standard logger across a normal send, a stall, a trickled
error body, a refused stream, a GOAWAY and HTTP/1 unsolicited bytes),
a replay allowed after the headers (`TestOneRequestPerSend`, the raw
listener counting request streams), `http.Client.Do` in place of
`RoundTrip` (`TestMalformedLocation`), one byte of the body read (a spy
body that fails on any `Read`), `After` from the signing time or
unclamped to the TTL, unsaturated or truncated digits, the DER not
compared, no stale temp removal, the contact's host and mailbox checks,
each redacting `Format`, a blocking open in `peer` (a FIFO in a key's
place), and in the fake the key id and contact checks. The second
review's (K1–K7), each killed: the read gate off
(`TestEarlyBytesNotLogged`, 200 sends against an answer sent with TLS
1.2's last flight, the standard logger captured; without the gate it
logs the marker on every run tried), the handshake detached from the
send's context with no socket deadline (`TestTimeoutMidHandshake`: Send
returns at its deadline and the fake's open connections reach zero
after its handshake would have finished), the socket never closed and
the body closed before it (`TestStalledPeerBufferedData`: an HTTP/2 201
with 16 KiB of DATA over a pipe that then reads nothing; Send returns at
once), a second connection handed out (`TestTransportShape`), the glob,
the regular-file check, the lock and the lock file's `O_NOFOLLOW`
(`TestLoadOrCreateKey`: a directory named `phone[1]` beside a `phone1`
holding a `.vapid-` file, a symlink and a directory with the prefix,
eight concurrent first runs ending with one key and no temp file), the
fake's JSON redaction (`TestFakeFormatRedacts`), elapsed time from
`Options.Now`, a backward reading not clamped, the 64-byte cap
(`TestRetryAfterBounded`, `TestRetryAfter`), and the mailbox escape
check in the package and the fake. The pointer to a pointer was found
by its test: with one pointer, `%s` of a wrapper struct printed the
secrets. Two survive, each covered by another layer: the handshake
detached from the context alone (the socket's deadline still ends it
on time), and the transport's deadline calls passed through (Go 1.27
makes them only with `WriteByteTimeout` set, which pneu doesn't). The
third review's (L1–L6), each killed: cleanup, the link or the key's
read through the path again, and the opened directory not compared
with its `Lstat` (`TestLoadOrCreateKey`, the swap and a final symlink),
either `Lstat` around a named file's open (an in-root symlink), no wait
for the body, HTTP/1 trusting `WroteRequest`, the HTTP/1 tail unwatched
or matched as a prefix, a failed write taken as sent or waited out
(`TestEarly201NotDelivered`, `TestAcceptedOnlyOnceSent`,
`TestWireTail`), h2 always offered (`TestOfferFollowsTransport`,
`TestHTTP1WhenTransportHasNoHTTP2`), the encoded mailbox judged and no
byte check, in the package and the fake, and the zero key's accessors
(`TestZeroKey`). One survives: the budgets started after sealing, which
takes microseconds no test can see.

**Known limit, network-specific NAT64.** A NAT64 translation prefix
other than the well-known `64:ff9b::/96` and `64:ff9b:1::/48` (both
refused, and tested) sits inside `2000::/3` and passes the address
check: on a network that uses one, a DNS answer for the push host in
that prefix can make pneu open a TCP connection to the IPv4 address it
translates to, a private one included. What that gets an attacker who
controls the answer: a connection attempt and a TLS ClientHello naming
the push host, nothing more. The certificate must be valid for that
name, so no request, no header and no body is ever sent. Discovering
the local prefixes (RFC 7050) isn't attempted.

Unverified until a real iPhone subscribes (Verify on the device, 4, 5
and 8). Since then (2026-12-12, the owner's iPhone): the host is
`web.push.apple.com`, its path passed `ParseSubscription`, the default
`https` contact was accepted, and Apple answered 201 to the
confirmation and the test, so it takes `rs` 4,096 and the 3,174-byte
body. Still unverified:

- **What Apple answers to a token it refuses** (assumed 403, so
  `unauthorized`).
- **That Apple honours `Topic` and `Urgency`,** and what it says with
  `Retry-After`.
- **That Apple's addresses pass the check** from this machine's
  resolver (they should: public unicast).

## As built: step 5a

The smallest whole path to a confirmed subscription on the phone: the
worker, the page's control, `subs.json`, the confirmation, and a test
notification. No mail notifies yet: arrival-driven notifications, the
ledgers, the account-sick notification and the digest are step 5b.

**No manifest.** The phone keeps the Home Screen app it has, made from
pages that carry `apple-mobile-web-app-capable` and the touch icon. The
WebKit announcement of Web Push for Home Screen apps (webkit.org, iOS
16.4) says a site added to the Home Screen is saved as a bookmark only
"if there is no manifest file configured to request web app behavior
(and no `meta` tag marking the site as web app capable)", and that "a web
app that has been added to the Home Screen can request permission to
receive push notifications". So the meta tag already makes this a Home
Screen web app, and nothing there says push needs a manifest. Verified
on the owner's iPhone (2026-12-12): with no manifest the prompt came,
and the subscription worked. If the sheet says notifications need the Home Screen
app while it is open from the Home Screen, a manifest is the fix, and iOS
takes a Home Screen app's settings when it is added: delete the app,
add it again and pair again.

### The worker

- **`/phone/push/worker.js`**, a `PhoneOnly` route with the new `Worker`
  flag, class `phone-worker` (`default-src 'none'`), `no-store`,
  `text/javascript`, never `Service-Worker-Allowed`. The script is
  `internal/web/templates/phone-worker.js`, embedded.
- **Only it answers `Service-Worker`.** `WorkerGate` runs first in each
  listener's outer handler (`Auth.Middleware`, so loopback and the client
  daemon; `PeerHandler`; the phone handler), before the host check,
  `/open`, the phone's gate page and the mux's own redirects: a request
  carrying `Service-Worker` goes on only on the phone listener, as a GET
  of exactly `/phone/push/worker.js` as sent (no query, not even an empty
  `?`; no other spelling of the path) with one `Service-Worker: script`,
  and is 404 otherwise. A worker is keyed by its script URL, so an alias
  would be a second script a page could register. Past the gate, the
  phone's gate page is never the answer to one (no session is a 403), and
  `routed()`, which wraps every listener's routes, answers 404 to one on
  any route but the worker's, and to the worker's route without it.
  `Checker` holds every answer to the same rule and holds `phone-worker`
  to that route and `text/javascript` (`TestWorkerGate` through each
  listener's outer handler, the client daemon's in
  `TestRefusedLocally`; `TestServiceWorkerRefused`: every route of the
  table through `routed`, and loopback, peer and phone handlers).
- **`worker-src`** on `phone-app` and `phone-compose` is the worker's
  absolute URL, built from the guard's host (`https://<name>:<port>/phone/push/worker.js`:
  a path without a trailing slash matches that file alone). The desk's,
  the link's and a phone writer that doesn't know its origin stay
  `'none'`.
- **The script:** `install` (`skipWaiting`), `push` (one notification
  from a `{v: 1, title, body, tag, path, badge}` payload; text without
  control characters, title 64 and body 400 code points; a tag only as
  `^[a-z0-9-]{1,64}$`; anything else shows "Something new in pneu.", so
  every push shows one), `notificationclick` (`openWindow` of `/` or a
  path exactly `/t/<ValidName>/<thread id>` on its own origin; the pages
  are outside the scope, so there is no window of the worker's to
  navigate), `pushsubscriptionchange` (nothing to do from a worker
  without network; the next open hands the new subscription over), and
  a `message` answering the page's policy probe. No fetch handler and
  no network: `TestPhoneWorkerScript` fails on `fetch`, `importScripts`,
  `XMLHttpRequest`, `WebSocket`, `EventSource`, `sendBeacon`, storage,
  `eval(` or any URL, and pins the listeners; `web/notify.test.js` runs
  the script against a stand-in global (payloads, bounds, clicks).
- **The policy probe** (device check 6): the worker reports whether
  `new Function` throws, which it does only under its own policy. The
  sheet adds a warning if it doesn't.
- **Found by the corpus:** the script's control-character class held a
  literal U+2028, a line terminator inside a regular expression literal,
  so the script didn't parse. Both engines refused to register it; it is
  ` ` now, and the node test parses the file.

### The page

- **Where:** the views sheet gains a Notifications item (a bell and the
  state's word), which opens a sheet of its own: the state in words, the
  command to run at the server when there is one, one button, and Close
  (`notify.js`, `drawNotify` in app.js; phone pages only, the desk's
  pinned unchanged).
- **States:** off (Turn on notifications), waiting (the number is on its
  way, or sent: `pneu phone confirm <name>`), on (`pneu phone test
  <name>`), broken (Set up again), unavailable, and the page's own: not
  a Home Screen app or no Push API, denied in Settings, one more tap
  needed, and "this phone no longer holds its subscription" (the server
  has one, the browser none).
- **Turning on, inside the tap:** `Notification.requestPermission()` and
  `register(worker.js, {scope: /phone/push/, updateViaCache: 'none'})`
  both start before any wait (iOS wants the prompt from the gesture);
  then, once the worker is active, `pushManager.subscribe` with the
  server's key, and the subscription posted with `ask=tap`. If WebKit
  refuses the subscribe as outside the gesture while permission is
  granted, the button becomes Finish turning on, a second tap.
- **Turning off:** unsubscribe, unregister, `POST
  /phone/notify/unsubscribe`; the server deletes the phone's
  subscriptions.
- **Each open:** the scoped tripwire (every registration that isn't
  exactly the allowed script at the allowed scope, in every populated
  slot, active, waiting and installing alike, is unregistered, one at a
  time, each `unregister()` awaited (`link.unregisterAll`); the sync
  line says it was removed only when every one answered true, else that
  one couldn't be removed, with `pneu phone reset` at the server; the
  desk's page does the same with Reset window data), then
  `registration.update()`, the policy probe, and the current
  subscription posted with `ask=open`, which is a no-op when it is the
  same one. The page clears the app badge.
- **The calls** (`PhoneOnly`, phone handler checks, the session cookie,
  `data` class, `no-store`): `GET /phone/notify/state`, `POST
  /phone/notify/subscribe` (urlencoded, exactly `endpoint`, `p256dh`,
  `auth`, `key`, `ask` once each, no query, 4 KiB; `ParseSubscription`
  is the only way in) and `POST /phone/notify/unsubscribe`. They live
  outside `/phone/push/` so the scope holds no route. The view never
  carries the endpoint or keys: state, name, the server's public key,
  whether a number was sent, whether an active one stands, a wait.

### The server

- **`phone/subs.json`**, the daemon's own, with `phones.json`'s file
  rules (temp, fsync, rename, fsync dir; 0600; parsed by token, every
  subscription re-parsed through `ParseSubscription`). Per pairing:
  name, the session hash it was made under, the next version, the last
  pending's time, the UTC day and how many pending ones were made that
  day, when a number was last confirmed in this pairing (kept through
  off), an active subscription and at most one pending, each with its
  version and the VAPID key's fingerprint. A
  pending one adds a salt, the number's salted SHA-256, tries, expiry
  and whether it was sent. The record lives as long as the pairing:
  turning notifications off, a 404 or 410, a discard or a restart leaves
  it, so versions never repeat (a late answer for an old version can't
  land on its replacement) and the gap and the day's count hold. A file
  pneu can't read leaves notifications unavailable until a restart and
  is never written over. Its cap is 256 KiB, above what sixteen phones
  each with an active and a pending subscription at every bound encode
  to (`TestSubsFileCap`, about 85 KiB; 64 KiB, the first cap, was too
  small); a write past it is refused before the file is touched. The
  file carries a format version, now 2, and any change to its format
  is a new version: a build reads only its own and refuses any other,
  so no build reads one format as another. (Version 1 was a
  development format, never run against a phone, and no migration
  reads it.)
- **A clock that ran ahead.** The last pending's time and the day are
  kept through off and restarts, so a clock stepped back holds the gap
  and the later day's count, within bounds: a last time more than a
  minute ahead (two gaps) holds nothing, and a day more than one day
  ahead counts as today with none made. Counting it as now would not
  do: nothing rewrites it until a pending one is made, so the 30
  seconds would start again at every try. The next pending one
  rewrites both (`TestNotifyFutureClock`).
- **`phone/vapid.pem`** from `webpush.LoadOrCreateKey` at first need (the
  state call, a subscription, a test), not at start. Loading it drops
  every subscription made under another fingerprint.
- **A subscription the page hands over:** one that doesn't parse is
  refused, logging only the push host; one made under another key is
  409 and the page subscribes again; the same as the pending or the
  active one is a no-op. `ask=open` never makes a first pending one (an
  unconfirmed subscription doesn't buzz at every open), only a rotation
  of an active one. Anything else becomes the pending one, at most one
  new pending every 30 seconds and ten a UTC day per pairing (429 with
  the wait; past the day's ten, until the next UTC day, and the sheet
  says so in hours), the old pending's send cancelled.
- **The confirmation** is written before it is sent: "pneu", "Your
  number for pneu phone confirm: NNNNNN", tag `pneu-confirm`, path `/`,
  nothing of any mail. Before each transmission, the first and every
  retry, the record's node must be in tailscaled's status with an
  address and an unexpired key, and whois of that address must pass
  `peer.CheckWhoIs` ("Before every send"); in doubt it waits and tries
  again. After that check the send's pairing must still be paired in
  the live generation as the session it was taken under, and its
  version still the pending one, or nothing goes. TTL is what is left
  of the ten minutes after those checks, so a slow check or a suspend
  never sends an expired number (under a second left, it isn't sent).
  Outcomes: 201 sent; 404 or 410 deletes the pending one; 401 or 403
  once more, then failed; 400 failed; 429, 5xx, network and address
  failures again after `Retry-After` or a backoff (5 s doubling to a
  minute), if a second of the ten minutes is left after the wait.
  A wake (the wake watch's `Woke`, as for pairing) cancels every send
  in flight, the confirmation's and a test's (a TTL worked out before a
  suspend may have run out under it), and discards every pending
  subscription and its number, in memory even if the file can't be
  written then; the phone turns notifications off and on for a new
  one. A number that reaches the phone late, whatever the cause, is
  still refused by its expiry: the ten minutes are on the wall clock.
  Failed shows as broken on the page.
- **A restart or a wake ends a confirmation in progress**, and the
  owner turns notifications off and on again in the app for a new
  number. A pending subscription on file at start is another process's
  (a wake or a discard it couldn't write, a stop mid-try) and is never
  confirmable: the start discards every one before confirmation can be
  asked for, and if that can't be written they are refused in memory
  all the same; the file is read once, at start, so they stay refused
  until a write carries their absence (`TestNotifyRestartEndsPending`,
  `TestNotifyWake` through a restart).
- **Nothing is written after `Close` begins** (`nclosed`, checked
  under `nmu` by the one writer, `saveSubsLocked`): once daemon.lock
  goes the file may be a successor's. Every other writer is joined by
  `Close` first (page calls with their connections, sends by
  `closeSends`, control calls by the control join); a wake isn't, and
  one that resumes after `Close` changes nothing
  (`TestNotifyWakeAfterClose`).
- **`pneu phone confirm <name>`**: first it asks the daemon (control
  `phone-notify-pending <name>`, answered `none` or `pending <version>
  <unix seconds of the last confirmation in this pairing, 0 for never>
  <whether that one is still active, 0|1>`, read strictly) what the
  number would confirm, before asking anything, so a stopped daemon is
  found first; the command reads no file. The phone's first
  subscription goes straight to the number. Any other, after a
  confirmation in this pairing (replacing the active one, or after it
  was turned off or dropped, which "first" never hides since the date
  is kept through off), takes a yes, with the line that one the owner
  didn't cause by reinstalling or resetting the app or turning
  notifications off and on is a reason to answer no and run `pneu
  phone remove` (above, "What the confirmation establishes"). Each
  number goes as `phone-notify-confirm <name> <version> <six digits>`
  (all checked before any handler), the version the one described;
  the daemon refuses a number for any other version, untried and
  unjudged ("run pneu phone confirm again"), so what was shown is what
  is promoted. Each try is written as taken before it is judged; a
  pending one whose three tries are on file (a stop after the last
  reservation, a discard not written) is refused before any comparison
  and discarded; three wrong or ten minutes discard the pending one;
  right makes it active and deletes the old one. The number crosses the
  socket once, from the terminal; it is never logged or stored but as
  its salted hash. A control call's value and error come back together
  through one channel (`guarded`). Once the number's line is written,
  any answer short of one (pneu stopping first, the socket's
  `unknown`; or a reply lost or late, since a slow fsync can promote
  after the two-second deadline) is `ErrOutcomeUnknown`: the command
  says the number for version N may or may not have been taken, and
  that `pneu phone list` shows the phone on version N if it was
  (`TestNotifyConfirmClosing`, `TestConfirmNotifyReplyLost`). Pairing's
  `phone-confirm` hasn't this shape: the daemon's right answer commits
  nothing durable (the pairing is written by `pneu phone add` itself,
  after the answer), so a lost reply leaves the phone unpaired; the
  command shows the error and asks for the number again, and a right
  one answers again with the same session.
- **`pneu phone test <name>`** (control `phone-notify-test <name>`):
  "Test notification: pneu reaches this phone." (since step 5b with the
  time it was sent, "Test notification (3:04:05 PM): …", and a fixed
  `Topic`), tag `pneu-test`, badge
  1, to the active subscription, after the same checks, again before
  its one retry. 404 or 410 deletes it; 401 or 403 once more, then
  broken; 400 broken; a busy service says when to try. No page can ask
  for one.
- **`pneu phone list`** gains NOTIFICATIONS (off, waiting, on, broken,
  the active version as "(version N)", and ", a number for version P
  waiting until HH:MM"), read from `subs.json`.
- **Removal:** every send, the confirmation's and the terminal's test,
  is in a registry by pairing (name and session) and version from before
  its first transmission until it has finished, cancelled or not. A
  reload that removes a phone, or re-pairs it under another session,
  deletes its subscriptions and cancels and joins every send of that
  pairing before `phones-reload` is acknowledged; one that outlives the
  wait fails the reload, and a reload repeated after it joins it again
  (`TestNotifyRevocationJoins`). `Close` does the same for every send.
  `pneu phone remove` says so.
- **Contact:** `"phone": {"port": N, "contact": "…"}`, validated by
  `internal/webpush/contact` (the rule moved out of `webpush` so config
  can use it without importing the sender); empty means
  `https://pneu.mckible.com/`, the project's URL, never a mail address.
- **Logs** name the phone and the push host; never the endpoint, keys,
  number or anything Apple wrote.

### Checked, and how

- Go tests under `-race`: `internal/phone/notify_test.go` against
  `webpushtest` and `tailscaletest` (the confirmation, tries and expiry,
  spent tries after a failed discard and a restart, removal joining a
  stalled send and a send that ignores its cancellation, the counters
  kept through off, a 410 and a restart, the day's cap, the checks
  before a retry and the TTL after a slow whois, `Retry-After` timed
  and past the expiry, `Close`, another key, every send outcome, the
  node check, the page's refusals, `subs.json`'s rules and cap,
  concurrency, a wake during a stalled send, the pending description
  and its version, Close during a blocked reservation, a clock that
  ran ahead), `internal/web/notify_test.go` (the worker route, every
  route refusing `Service-Worker`, the script, the three calls, the
  policy; `Checker` holds a worker answer to the gate's own rule, so a
  queried or respelled worker URL answered 200 fails it),
  `internal/control` and `cmd/pneu` for the commands, and
  `TestLoopbackServerGate` at the real `http.Server`.
- **The hostile corpus** gains a load of its own, `harness.html
  ?only=workers`, in both engines. It runs in real time (Chromium's
  virtual time doesn't wait on the worker process, and its clock ran out
  under the registration), its load event held by a frame run.sh's
  server answers once the results are written. run.sh's harness origin
  plays the worker gate, serving the shipped script with the headers
  the phone listener sends (`worker-headers.json`, pinned by
  `TestHarnessWorkerHeaders`), and gate first as the listener does: a
  query or any other spelling is 404 ahead of everything, and the
  worker's own fetch without the harness's cookie (the session) is 403.
  Eight checks, passing in Chromium and WebKitGTK 2.54, none skipped:
  only the one script registers (others 404, a scope wider than its
  directory refused); `worker.js?x` doesn't register and the gate saw
  it asked for as a worker; without the cookie the worker doesn't
  register (run.sh checks the gate refused both); the shipped worker's
  probe finds its policy applied; a probe worker under that policy has
  `fetch`, `importScripts` and eval refused (and run.sh fails the run if
  either target reaches the server); under the phone page's own policy,
  a page can register only that script at that scope and make no
  dedicated worker; the desk's page unregisters everything; the phone's
  page leaves exactly the allowed registration and says so. WebKit's
  service worker API refuses a srcdoc document (registration is a
  SecurityError there, and it sees no registrations), so these checks
  load their pages at real URLs, the shim put in by run.sh's server.
  In Chromium an `update()` never settles while the harness holds its
  load event (likely why; not verified), so nothing there waits on one.
- Screenshots: `scripts/phoneshot` with a shot's `init` script standing
  in for the registration and subscription headless Chromium can't
  make; `TestPhonePreview`'s guard answers the calls.

### On the iPhone (owner's checks)

In order; each answers a "Verify on the device" item. pneu must be
running the new build, and the phone open from its Home Screen icon.

Done on the owner's iPhone, 2026-12-12: 1 to 7 (the prompt from the
tap, the scope and the host, the number, confirmed at the terminal, no
worker-policy warning, the badge set and cleared, the tap opening the
inbox in the Home Screen app). Not yet: 8 (off and on again) and 9
(`pneu phone reset`).

1. **Turn on (1).** Views → Notifications: it says Off with "Turn on
   notifications". Tap it: iOS asks to allow notifications; allow. A
   failure: the sheet says notifications need pneu opened from its Home
   Screen icon (iOS doesn't treat the app as a web app: see "No
   manifest" above), or no prompt appears (the request didn't count as
   the tap's).
2. **The scope (3) and the host (4).** The sheet goes to Waiting, and
   the server's log has "a new subscription on web.push.apple.com is
   pending". A failure: "wouldn't subscribe (…)" (iOS refuses a
   registration whose scope holds no page: this design goes back to
   review), or the server refuses the subscription and logs another
   host (add it to `webpush.Hosts` once seen).
3. **The number (5).** Within a minute a notification: "pneu", "Your
   number for pneu phone confirm: NNNNNN". The log says the push service
   accepted it. A failure: the log says "the push service refused
   pneu's key twice" (likely the `sub` contact: set `"contact"` to a
   `mailto:` address, restart, and turn notifications off and on), or
   "refused it (<code>)" with another code; the sheet says Broken.
4. **Confirm.** `pneu phone confirm iphone`: it says it confirms
   iphone's first subscription (on a phone confirmed before, even one
   turned off since, it says when and asks for a yes); type the
   number: it says confirmed; the sheet says On when pneu next comes to
   the front or the sheet is opened (the page asks for the state again
   at each return's hello and as the sheet opens; found on the device:
   at first it asked only when the page loaded, and an installed app
   coming back isn't loaded again). `pneu phone list` says on.
5. **The worker's policy (6).** The On sheet has no warning about the
   worker's policy. A warning means WebKit doesn't apply a worker
   script's response policy: stop and report it.
6. **A test and the badge (9).** `pneu phone test iphone`: "sent", and the
   phone shows "Test notification (3:04:05 PM): pneu reaches this phone." with a 1 on
   the app's icon. Opening pneu clears the 1. A failure: no badge (the
   worker can't badge), or it stays after opening (the page can't).
7. **The click.** Tap a test notification: pneu opens at the inbox, in
   the Home Screen app. (Which window opens and whether the cookie rides
   along is check 10, with step 5b's notifications that name a thread.)
8. **Off.** Views → Notifications → Turn notifications off: Off; `pneu
   phone list` says off; `pneu phone test iphone` says the phone has no
   confirmed subscription.
   Turn it on again and confirm (steps 1 to 4) before the next; within
   30 seconds of the last it says to wait.
9. **Reset (13).** `pneu phone reset iphone`, then open pneu: the sheet
   says this phone no longer holds its subscription (storage and the
   worker were cleared). A failure: it still says On, with no
   subscription lost (Clear-Site-Data doesn't reach an installed app's
   worker). Turn it on again to finish: `pneu phone confirm iphone` now
   says the new subscription replaces the one confirmed today; answer
   yes, then the number.

## As built: step 5b

What buzzes: a notification for mail that arrives at now, and one for
an account whose mail stops, each to a phone's confirmed (active)
subscription. Not the digest (step 6), not compose. The worker script,
the CSP and the policy classes don't change, nor does any route
(`TestListenerRoutes` is as it was): the payloads fit the worker step
5a shipped.

### What buzzes, by the code's names

- **The trigger** is attention's, and only a pass's: `Options.OnBuzz`
  runs after the commit that wrote a message's *first* verdict, naming
  the messages whose verdict `Buzzes()` (docs/attention.md "Read by the
  buzz"). Nothing else queues mail: not a correction (`SetUser`,
  `CreateRule`, `Apply`), a model's answer, a re-decision, a load, a
  replay or a restart (a restart's catch-up has no arrival: its files
  predate the cutoff).
- **`Verdict.Buzzes()`**: `Arrived` set, `Out` zero, not `Kept`, `By ==
  ByRule`, `Attention == Now`, `Verified`. By rule at now on a verified
  From is three decisions in `decide`: the user's own rule (`Ruled`),
  a known correspondent (`KindPerson`), and a GitHub mention, review
  request or assignment for an owner named in `--github`
  (`KindNotification`). **GitHub buzzes**: a decision the brief left
  open. The design's words are "a known correspondent or the user's own
  rule"; the named owners are the user's own setting, the notice is
  verified as GitHub's, and `now` means interrupt me, so leaving it out
  would make the bar's accent say now with no buzz. One line in
  `Buzzes()` changes it. `ByUser` never buzzes, whatever it says or
  carries; `ByModel` is never now (the parser and the store refuse it).
- **Decided once, at the first verdict.** A message whose first verdict
  was today and which a later rule or a retried verification raises to
  now has a verdict that `Buzzes()` but never queued one: the user's
  rule made afterwards is a correction, and a verification that failed
  for now loses the buzz as arrival loses one. Accepted, as arrival's
  losses are.
- **At the moment of sending**, at every transmission, after the node
  and pairing checks, `Config.Mail` (`web.Server.Buzz`) reads it all
  again. First the optional reads: the thread, and the badge's scan
  (bounded at 3 seconds; one that fails or times out leaves the badge
  out). Last, the message's own: notmuch's `(id:…) and tag:inbox and
  tag:unread` matching it, then `attention.Engine.BuzzCheck` on the file
  names notmuch gave, which under the account's lock requires the
  account healthy and sorted, the verdict `Buzzes()`, its `Files` those
  names (a sync can put other files under the same Message-ID), and its
  `Rev` the rules' current revision. A verdict from before a rule change
  is refused, not decided again there (that means verifying and reading
  mail, never under that lock); the pass after the change re-decides
  it, and the buzz in between is lost. The same lookup and check also
  run first, so a message that doesn't buzz costs no scan. Anything
  else is `web.ErrNoBuzz` and nothing is sent; the send ends. A thread
  at now through an older message lends nothing: the check is on the
  message. Then, the message built, `current` once more, just before
  the send: a phone that turned notifications off or confirmed a new
  subscription during the build gets nothing on the old one.

### The payload

`{"v":1,"title":<sender>,"body":<subject>,"tag":<tag>,"path":<path>,"badge":<n>}`,
built by the server (`phone.mailPayload`), checked against
`webpush.MaxPayload` (`TestBuzzPayloadBound`: at every bound, four-byte
sender characters and an all-`<` subject, it fits).

- **title**: From's display name, else its address; **body**: the
  subject, "(no subject)" when empty. Both `web.buzzText`: valid UTF-8,
  control and format characters out (a bidi override among them), runs
  of space one space, 64 and 180 code points with an ellipsis.
- **path**: `/t/<account>/<thread>`, only when both match their route
  rules (`config.ValidName`, `threadIDRE`), else `/`; the worker's
  exact-match rule opens it.
- **badge**: the unread threads at now across the sorted accounts, from
  the bar's own tally; omitted when a tally doesn't read whole.
- **tag**: per message, `m-` and 32 hex of a hash of account and
  message-id. The brief said the tag is the Topic; that would make a
  second message in the same thread replace the first without
  alerting, so it is the message's instead: a retry that delivers twice
  still replaces itself silently, and another message alerts. The
  Topic's alphabet (base64url, upper case) isn't the worker's tag
  pattern either.
- **Topic**: `Key.Topic(account, thread)`, so the push service keeps
  only a thread's newest undelivered notification. None when the
  thread id isn't known. `Urgency: high`; TTL what is left of the hour
  from the reservation, at most `webpush.MaxTTL`. Nothing about the
  mail is in a header.
- `pneu phone test` now carries the time it was made and a fixed Topic
  (`Key.Topic("", "test")`; no account is empty, so no thread's), so
  the device check of tag and Topic can tell two tests apart.

### Sending

- **Queued, never waited on.** `Arrived(account, ids)` (attention's
  `OnBuzz`) and `AccountStatus(account, gmi.Status)` take `bmu` alone,
  append and signal. One dispatcher goroutine (`buzzLoop`, started with
  the listener, joined by `Close`) takes the queue.
- **Bounds:** 64 arrivals waiting (`MaxBuzzQueue`), 8 mail and account
  sends in flight across phones (`MaxBuzzSends`). Past either the
  notification is dropped, never reserved, never sent late, and the log
  says how many. Arrival's own window bounds a burst before this: only
  mail Gmail received in the half hour before the pass and after the
  start arrives, so a sync after a long outage, or a restart, brings
  none.
- **Reserved before it starts.** For each paired phone whose active
  subscription isn't broken (never a pending one), the dispatcher adds
  a `reserved` entry to `buzzed.json` (or the transition's sends to
  `sick.json`) and writes it; only a written reservation starts a send.
  An entry already there for that key is skipped: a message buzzes a
  device at most once, ever. A write that fails sends nothing.
- **Each send** is a registered job like the confirmation's
  (`jobMail`, `jobSick`), so a removal, a re-pairing, a wake and `Close`
  cancel and join it, and so do turning notifications off, a confirmed
  replacement and a 404/410's deletion (that pairing's sends to its
  active subscription, joined outside `nmu` within 5 seconds before the
  call answers; of two sends that hear 404, only the one that deletes
  joins). A wake moves a wake generation on under `nmu`: an arrival or
  a state the dispatcher took before it registers no send after it. Before every transmission: the node check, the
  pairing and the version still the active one and not broken
  (`current`), then the message built (`transmitBuilt`): the mail read
  above, or the account's transition still its last.
- **P11:** 201 accepted; 404 or 410 deletes the active subscription;
  401 or 403 once more with a fresh token, then broken; 400 broken; 413
  dropped as a bug, the subscription kept; 429 and 5xx (answered
  without accepting), an address refusal, and `webpush.CodeNotSent`
  (no answer, and not a byte of the request written: resolve, dial,
  TLS, or before the transport's first write) retried after
  `Retry-After` or the backoff (5 s doubling to a minute) while a second
  of the hour is left after the wait. No answer once the request began
  to go out (`CodeNetwork`) is `unknown` at once, never tried again:
  Apple may have it, and a second copy could show the message twice
  (its tag replaces one still on screen, not one dismissed). Every
  outcome goes on the reservation (below).

### An account going sick

- **States** (`phone.Sickness`, `sicknessOf` over `gmi.Status`), only
  for an account whose first pull completed (mail never flowed
  otherwise): `reauth` (Gmail refused its token: expired or revoked,
  the one that matters), `unauthorized` (its credentials are gone),
  `failing` (every sync failed for `SickAfter`, 30 minutes, from the
  first failure of the run this listener saw: cleared by a success,
  started again at a wake, never measured from a last success across a
  sleep), and
  `ok` (ready, its last sync succeeded, and one has succeeded in this
  process). Anything else says nothing. `unconfigured` can't happen to
  a pulled account.
- **Fed** at each sync's or re-auth's end (gmi's `OnSynced`, `OnAuth`)
  and every minute (`watchAccounts` in cmd/pneu: credentials that vanish
  run no sync, and a failing account's backoff can outlast 30 minutes).
- **In order.** Each observation is queued in the order it came (8 an
  account at most, the oldest going first), so ok then reauth again,
  both before the dispatcher runs, is a recovery and a new transition.
  A state other than the last observed moves the account's generation
  on (an atomic the observation and its sends carry): a state already
  left when the dispatcher records it notifies no one, and a send whose
  state was left since sends nothing more.
- **A transition** is a state other than the one `sick.json` last
  recorded for the account. Into a sick state, it is recorded with its
  `since` (this process's clock) and one notification reserved for each
  phone, then sent; the same state again, across a restart too, is
  nothing; back to `ok` is recorded and sends nothing, so the next
  sickness is a transition again. `ok` needs a sync that succeeded in
  this process: gmi's status starts clean at every start, and an
  account that was sick would otherwise read ok until its first sync
  and notify again after it. At most `SickDailyCap` (3) transitions an
  account notify in a UTC day; past it the transition is recorded and
  logged, unsent. The cap's day is a high-water mark, as a
  subscription's is: a clock stepped back keeps the day it counted (one
  more than a day ahead of the clock is let go).
- **Retired accounts.** At start `sick.json` keeps only the configured
  accounts (`phone.Config.Accounts`), so old names never hold its 64
  places; a new account refused for room is logged.
- **The notification** carries the account's name and fixed words:
  "Mail for work has stopped: Gmail refused its access, which has
  expired or been revoked. Run pneu account auth work at the server."
  (unauthorized: "its Gmail credentials are gone"; failing: "hasn't
  synced for half an hour. pneu at the server says why."), title
  `pneu`, path `/`, tag `s-` and a hash of the account (a later one
  replaces it), Topic `Key.Topic(account, "")`. At each transmission
  the transition must still be the account's last: one that recovered
  meanwhile sends nothing.

### The ledgers

Under `phone/`, the daemon's own, with `subs.json`'s discipline (0600 in
the 0700 directory, `O_NOFOLLOW`, size-capped, parsed by token with
every key once and nothing else, temp + fsync + rename + fsync dir,
written only under `nmu`, nothing once `Close` has begun). Each carries
`"version": 1`; a build reads only its own version. A ledger that
doesn't read leaves its kind off until a restart reads it, is never
written over, and `pneu phone list` says "its ledgers don't read".

`buzzed.json`:

```json
{"version": 1,
 "entries": [{"phone": "iphone", "session": "<64 hex>", "version": 4,
              "account": "work", "message": "<64 hex>",
              "at": "2026-12-12T14:03:00Z", "out": "accepted"}]}
```

Keyed by (phone, session, subscription version, account, message);
`message` is a SHA-256 of account and Message-ID, so the file names no
mail. Kept `BuzzKeep`, a week, from `at`; pruned at each reservation; at
most 4,096 entries, past which a reservation is refused (never another
entry dropped for it). A week is far past any second arrival: a message
arrives only at its first verdict and only within half an hour of
Gmail's receipt; a wall clock stepped back by more than a week is the
limit.

`sick.json`:

```json
{"version": 1,
 "accounts": [{"account": "work", "state": "reauth",
               "since": "2026-12-12T14:03:00Z", "day": "2026-12-12", "count": 1,
               "sends": [{"phone": "iphone", "session": "<64 hex>", "version": 4,
                          "at": "2026-12-12T14:03:00Z", "out": "accepted"}]}]}
```

Each account's last transition only, keyed (account, state, since), so
it is as long as the configured accounts (64 at most); `day` and
`count` are the cap's. The digest's ledger, step 6, will be a third
file beside them.

**Outcomes:** `reserved` (no outcome written: may have been sent),
`accepted` (201, all the protocol says; never "delivered"), `refused`
(the push service refused it for good), `unsent` (nothing was
transmitted: the message stopped buzzing, the account recovered, the
pairing or subscription changed, the hour ran out, cancelled first),
`unknown` (something was transmitted and no answer says what became of
it). Nothing in a ledger is ever sent again, whatever its outcome. A
settle that can't be written leaves `reserved`.

### Visibility

- **`pneu phone list`** adds ", last accepted Dec 12 14:03" to a phone's
  notifications: the newest accepted entry for that pairing in either
  ledger (read-only, no daemon). Broken is already there.
- **Logs** carry fixed words, the phone's name and the account's:
  "the push service accepted a mail notification for work", "a mail
  notification for work: unsent (the message no longer buzzes)",
  "account work is reauth; notifying 1 phone(s)". Never a sender, a
  subject, a Message-ID, a thread, a path or an endpoint
  (`TestBuzzPayload` reads the log for each).
- **status.json** gets nothing.

### Checked, and how

- `internal/phone/buzz_test.go`, under `-race`, against `webpushtest`
  (which decrypts) and `tailscaletest`, with a table standing in for
  `Config.Mail`: the exact payload and headers; at most once a device
  across repeats, a burst and a restart, another message and the same
  id on another account still sent; a pending-only phone gets nothing,
  and beside an active one mail goes to the active endpoint; the
  at-send check before the first try and between a 503 and its retry
  (unsent), and after a transmission with no answer (unknown); the
  reservation on file, reserved, at the moment of the send, and
  nothing sent when it can't be written (mail and sickness); every P11
  outcome; removal, a wake and `Close` cancelling a stalled send; both
  bounds; the transitions (never pulled, the same state, a restart,
  recovery, unauthorized, the day's cap), `sicknessOf`'s table, a
  recovery before the send; both ledgers' formats and refusals, an
  unreadable one left alone.
- `internal/attention/buzz_test.go`: `TestBuzzes` (the predicate) and
  `TestOnBuzz` (which messages a pass names; above).
- `internal/web/buzz_test.go`: `Server.Buzz` on the fixture mail (the
  words, the path, the badge as the bar counts it), refusing a
  correction, no arrival, an unsorted account, another account, read,
  archived, and a correction landing during the reads; `buzzText`.
- `web/notify.test.js`: the shipped worker shows a mail payload and a
  sickness payload as built, tag, path and badge.
- **Mutations**, each run against its test: removing the once-a-device
  check, giving mail to a pending subscription, dropping the at-send
  read, ignoring a failed reservation (mail), the same-state check, the
  ok record, the never-pulled rule, the 30 minutes, the daily cap, both
  bounds, the recovered check, and in attention and web `By == ByRule`,
  `Verified`, the arrival, the first-verdict-only rule, the start
  cutoff, the notmuch tags, the post-read verdict check and the sorted
  check: each fails a test. Two survive, each held by another check:
  letting a mail job pass `current` with a pending version (a mail job
  only ever takes the active subscription's endpoint and version, so
  no pending one is reachable), and ignoring a failed `sick.json`
  write (the at-send transition check reads the memory a successful
  write alone sets; with both removed the test fails).
- The hostile corpus, in both engines, unchanged and passing: the
  worker script and every policy are as step 5a left them.

### Review fixes (P1…P10)

A review of the first build found ten; each is fixed, tested and
mutation-checked.

- **P1, mail to a subscription turned off or replaced during the
  build.** `current` again after the build; `Unsubscribe`, a confirmed
  replacement and a 404/410 cancel the pairing's sends to its active
  subscription and join them (`TestBuzzOffDuringBuild`,
  `TestBuzzRecheckAfterBuild` with a subscription marked broken, which
  cancels nothing, `TestBuzzGoneCancelsOthers`).
- **P2, a lost answer shown twice.** `webpush.CodeNotSent` (a new code:
  nothing written to the connection, read after it is closed) is the
  only network failure retried; `CodeNetwork` is `unknown` at once
  (`TestBuzzRecheck`'s lost answer, the message still buzzing, one
  transmission; `TestBuzzNotSentRetried`; webpush's own tests: nothing
  resolved and a handshake that times out are `not-sent`, a dropped
  answer `network`).
- **P3, a read during the badge's scan.** The message's lookup and
  `BuzzCheck` are the last reads (`TestBuzz` reads it during the scan).
- **P4, the verdict joined by Message-ID alone.** `BuzzCheck`
  (`TestBuzzCheck`: other files, an unverified verdict, a rule change
  before and after its pass, an unhealthy account).
- **P5, sends after a wake.** The wake generation; `Woke` joins what it
  cancelled (`TestBuzzWakeGeneration`; `TestBuzzCancelled` now needs
  every send ended when the call returns).
- **P6, observations in order** (`TestSickObservationsInOrder`,
  `TestSickSuperseded`).
- **P7, the failing clock** (`TestSickFailingClock`).
- **P8, the cap across a clock stepped back** (`TestSickCapClockBack`).
- **P9, retired accounts** (`TestSickRetired`).
- **P10, a restart over a reservation with no outcome**, both ledgers:
  no transmission, the reservation intact (`TestRestartOverReservation`,
  which fails if a start drops reserved entries).

Survived, as equivalent: removing the check that a sickness already
waiting isn't queued twice (it only saves a dispatch; the ledger's
same-state check holds).

### On the iPhone (owner's checks)

In order, after steps 1 to 4 of step 5a's checks (notifications on and
confirmed), with pneu running the new build and the phone's pneu
opened once from its Home Screen icon. Each answers a "Verify on the
device" item where it names one.

1. **The test's new words.** `pneu phone test iphone`: the phone shows
   "Test notification (3:04:05 PM): pneu reaches this phone." with the
   time it was sent. `pneu phone list` doesn't yet say "last accepted"
   (tests aren't in a ledger).
2. **Tag (8).** Lock the phone. `pneu phone test iphone`, then within a
   minute again. Notification Center holds one pneu test, showing the
   later time. Note whether the second lit the screen or sounded: the
   design wants a replaced notification not to alert again, and a mail
   retry relies on it.
3. **Topic (8).** Put the phone in Airplane Mode (Wi-Fi off too). Run
   `pneu phone test iphone` twice, a few seconds apart: both say sent
   (Apple accepted them). Turn Airplane Mode off: one test arrives,
   showing the second time. Two arriving means Apple delivers both
   despite the Topic; that is harmless (the tag replaces), but say so.
4. **A mail buzz.** On the desk, open a thread from an address you can
   send from elsewhere, `m`, `s`, and check the dialog says the sender
   is verified; `1` makes the rule now. Send yourself a new message from
   that address. Within a sync (30 seconds, or at once with push sync)
   the phone shows the sender's name and the subject, and pneu's icon
   shows the number of unread threads at now. The server's log says
   "the push service accepted a mail notification for <account>", and
   `pneu phone list` says "last accepted" with the time. No buzz: check
   the log for "no longer buzzes" (it was read at the desk first, or
   the account isn't sorted), and that attention is on for the account.
5. **The click (7, 10).** Tap that notification. Right: pneu opens on
   that thread inside the Home Screen app, signed in. The one-tap or
   pairing page instead means the session cookie didn't ride on the
   notification's navigation (10): report it. "cross-site request
   refused" means the click's request said neither `none` nor
   `same-origin` (7): report it. Safari opening instead of the app is
   also a report.
6. **Once.** At the desk, mark that message unread again (and archive
   and return it, if you like): no second buzz. Mail from the same
   sender in a new message does buzz.
7. **Not now.** Mail from an address with no rule and that you've never
   written to: no buzz. Mail from that rule's sender that you open at
   the desk within the second after it lands may not buzz either: the
   send is checked against the database just before it goes.
8. **An account going sick.** Only if you want to see it: at the server,
   `mv` the account's lieer credentials file (`.credentials.gmailieer.json`
   in its gmi directory) aside. Within a minute the phone shows "Mail
   for <account> has stopped: its Gmail credentials are gone. …". Move
   it back; after the next sync the log says "account <account> is
   syncing again". Doing it again sends one more (three a day at most).
   An expired token shows the reauth wording the same way, once, when it
   happens.

## As built: launch

Measured on the fixture phone server (headless Chromium, warm cache),
first paint waited for the page and then for 17 conditional requests
on `/static/` (16 scripts and app.css, each a 304): two round trips
where one would do. Nothing was compressed, and after each update the
files were fetched again whole. Now the pages name each file by its
hash, so a warm launch fetches the page and no file under `/static/`,
and a cold one fetches the files gzipped.

- **Pinned.** base.html names app.css and every script it lists through
  the template func `static` (`/static/app.js?v=<v>`; an unknown name,
  or the SVG, is a template error). `v` is 16 hex of a SHA-256 over the
  file's bytes and the header lines a pinned answer carries (`data`'s
  set, its Content-Type, the pinned Cache-Control; not `Pneu-Instance`,
  which is random per process): the browser keeps a pinned answer's
  headers as long as its body, so a repaired header is a changed URL
  too. A GET or HEAD whose query has exactly one `v`, the file's
  current one, answered 200 or 304, goes out `Cache-Control:
  max-age=31536000, immutable` (`CachePinned`, through the route's
  `Versioned` flag and the policy writer, never set by the handler).
  Never a 206, which would keep a piece of a file for good, and never
  an answer that carries `Clear-Site-Data`, which no hash covers.
  Anything else on `/static/`, a missing, wrong or doubled `v` and the
  404s included, is `no-cache` as before. The identity ETag is still
  the content hash.
- **Why `no-cache`'s reason still holds.** `/static/` is `no-cache` so
  that a repaired file replaces a bad one at the next load. Pages are
  `no-store` and name each file's current hash, so a repaired file is a
  new URL at the next page load, and the bad one is never asked for
  again. Reset window data and `pneu phone reset` (`Clear-Site-Data`
  cache) still clear the store.
- **Not pinned.** The favicon: an SVG's sandbox is another class's
  header, and a favicon blocks no paint, so base.html links it as
  written. The scripts a page's JS loads later by a fixed path (app.js's
  fallbacks for trackers.js, mailframe.js and triage.js, viewer.js's
  marked.umd.js) stay unversioned and revalidated. The committed harness
  pages are compared and written with the `?v=` taken out
  (`TestHarnessThreadPage`), so an edit to a static file doesn't
  regenerate them, and the corpus serves the plain paths.
- **A client daemon never pins.** Its proxy drops the server's
  Cache-Control and ETag and applies the route's own, and nothing on
  its side marks an answer pinned: it can't check a hash the server's
  page named, so it stays `no-cache`, revalidating by refetch as N2
  says (docs/client.md).
- **gzip, for `/static/` only.** At start each `.js`, `.css` and `.svg`
  is gzipped (best compression) and kept if smaller: 754 KB of files
  become 240 KB. A GET or HEAD with no `Range` whose `Accept-Encoding`
  lists `gzip` with a non-zero q gets `Content-Encoding: gzip` and the
  ETag `"<hash>-gz"`, the compressed bytes' own hash; every answer for a
  file with a gzip form, its 304s too, carries `Vary: Accept-Encoding`.
  A range is served from the identity bytes. The client proxy strips
  `Accept-Encoding`, and `Admit` refuses any coding, so the link carries
  identity as before. Pages, mail and JSON stay uncompressed: they put
  text a sender controls beside text that is private, which compressed
  under TLS is the shape BREACH reads back. The static files are
  public, the same for everyone.

### Launch images

From the tap on the Home Screen app until the page first paints, iOS
shows a blank screen, and most of that time passes before pneu has sent
a byte. The only thing iOS will paint there is an
`apple-touch-startup-image`. Now there is one for every current iPhone
screen, in light and dark: the app's background with the mark faint at
its centre, which is how the empty list looks, so the app seems to be
there already when it opens.

- **The route.** `GET /phone/launch.png` sits beside the icon's route. It
  is `PhoneOnly`, `Pairing` (the page is added before it is paired) and
  `data`, with `image/png` (a refusal is `text/plain`) and `no-cache`. It
  shares the icon's exemption, because iOS most likely reads the images
  itself when the page is added, as it reads the icon, outside the page
  and with no `Sec-Fetch-Site` or with `none`. The flag `Icon` is now
  `HomeScreen` ("what the phone's system reads itself when the page is
  added"). `PhoneHandler` exempts a request only when its route carries
  the flag, its path is that route's pattern exactly as spelled, and
  that pattern is one of the two constants, `PhoneIconPath` and
  `PhoneLaunchPath`. So a flag set on a third route by mistake exempts
  nothing. The exemption itself is the same: a GET or HEAD with no
  `Sec-Fetch-Site`, with `none` or with `same-origin`, never `same-site`
  or `cross-site`. Everything else holds: the connection must be a live
  paired phone's (whois at accept, `Identify`), and Host must be exact.
  What a request without the header can get is still only public files
  that are the same for everyone, and now that includes images drawn
  from this repository's own template and stylesheet colours.
- **The query is closed.** `size=<W>x<H>` must be one of the table's
  pixel sizes and `scheme` must be exactly `light` or `dark`, each given
  once. A `v` may be given once and its value is never read. Anything
  else, such as a missing or doubled parameter, an unknown key, a size
  not in the table or a malformed query, is a 404.
- **The sizes.** Portrait only, with each size in CSS px at its scale,
  then in pixels:

  | CSS px | scale | pixels | iPhones |
  |---|---|---|---|
  | 375x667 | 2 | 750x1334 | SE (2nd, 3rd gen.), 8 |
  | 375x812 | 3 | 1125x2436 | X, XS, 11 Pro, 12 mini, 13 mini |
  | 414x896 | 2 | 828x1792 | XR, 11 |
  | 414x896 | 3 | 1242x2688 | XS Max, 11 Pro Max |
  | 390x844 | 3 | 1170x2532 | 12, 12 Pro, 13, 13 Pro, 14, 16e |
  | 428x926 | 3 | 1284x2778 | 12 Pro Max, 13 Pro Max, 14 Plus |
  | 393x852 | 3 | 1179x2556 | 14 Pro, 15, 15 Pro, 16 |
  | 430x932 | 3 | 1290x2796 | 14 Pro Max, 15 Plus, 15 Pro Max, 16 Plus |
  | 402x874 | 3 | 1206x2622 | 16 Pro, 17, 17 Pro |
  | 440x956 | 3 | 1320x2868 | 16 Pro Max, 17 Pro Max |
  | 420x912 | 3 | 1260x2736 | Air |

  iOS takes a launch image only when its pixel size is exactly the
  screen's. It doesn't build one from a manifest. iPads, landscape and
  any screen not listed get no image, and stay blank as before.
- **The links.** The template `phone-launch` (base.html) gives one
  `<link rel="apple-touch-startup-image">` for each size and scheme, 22
  in all. Its media is `screen and (device-width: 375px) and
  (device-height: 812px) and (-webkit-device-pixel-ratio: 3) and
  (orientation: portrait) and (prefers-color-scheme: dark)`, in CSS px
  and not points. Its href is `/phone/launch.png?size=1125x2436&scheme=dark&v=…`.
  The pairing page (phone.html, whose set now parses base.html as
  well) and the app's phone pages (under `{{if .Phone}}`) both include
  it. `v` is 8 hex of a SHA-256 over everything the images are drawn
  from: a format version, the mark template's text, the colours, the
  geometry and the table. So a changed image gets a changed URL, and
  rendering a page doesn't draw any image. The links add about 6 KB to
  every phone page (pages are uncompressed). The committed harness
  pages hold the links without their `v`.
- **The drawing.** Each image is drawn in Go with the standard library
  only. The screen is the phone's `--bg` for the scheme, from
  phone-tokens.css (`#ffffff` light, `#000000` dark), the ground its
  pages paint. The mark sits at the centre, 160 points square (480
  pixels at 3x), in the empty list's watermark colour,
  `color-mix(in srgb, --fg 9%, --bg)` with `--fg` `#000000` or
  `#ffffff`: `#e8e8e8` light, `#171717` dark. `TestLaunchColours`
  checks the four colours against phone-tokens.css, and the 160px and
  the 9% against app.css's `.empty-mark`, which nothing on the phone
  overrides but its place. The page's top may be under the status bar
  or below it (`default` status bar style, "The status bar and the safe
  areas"), but its bottom is the screen's, so the phone's empty mark,
  the online list's and the shell's, stands half the screen's height up
  from the page's bottom: `--screen-h`, in phone-tokens.css by the same
  device sizes the images are chosen by (`TestLaunchScreens`). (Until the phone took its own tokens the grounds were
  app.css's fallbacks, `#fbfbfa` and `#16181c`; `v` covers the colours,
  so the change is a new URL.) The mark comes from base.html's `mark`
  template itself, read from the file: its two paths are absolute
  M/L/V/Z polylines in a 15x15 box, stroked 1 wide with round joins. A
  path with any other command, or with a point outside the box, fails
  the image and is never guessed at. A pixel's coverage comes from the
  distance between its centre and the nearest segment, anti-aliased
  over one pixel and clipped to the box, where both stems end. The PNG
  is paletted, a ramp from the background to the mark's colour, and
  about 10 KB. It matches `rsvg-convert`'s rendering of
  brand/mark.svg to within anti-aliasing (a mean difference of 0.05/255
  at 600 px). Each (size, scheme) is drawn on its first request, in
  about 35 ms at 3x, through one `sync.OnceValues` per table entry,
  built at start. The route answers before a session exists, so the
  most work a paired node can cause is 22 drawings a process, never one
  a request.
- **Unverified off the device.** These are not known for certain:
  whether iOS reads the images when the page is added or at launch,
  what the request carries, whether it applies `prefers-color-scheme`
  in the media query, and whether it keeps the image it read for the
  app's lifetime, as it does with the icon. Nothing about launch images
  can be checked in Chromium or in WebKit off an iPhone.

On the device, once the server runs this build:

1. Delete pneu's Home Screen app (touch and hold it, Remove App,
   Delete). Any image iOS read before stays until the app is deleted.
2. In Safari, open the phone's address, then Share, Add to Home Screen,
   Add.
3. Pair again from the Home Screen app: `pneu phone remove <name>`,
   `pneu phone add <name>` at the server, then the code and the number.
   The new Home Screen app has its own cookies.
4. Turn notifications on again from the views sheet's Notifications,
   and confirm them with `pneu phone confirm <name>` at the server and
   the number the notification carried.
5. Close the app (swipe it away in the app switcher), set the phone to
   Light in Settings, Display & Brightness, and tap the Home Screen
   app. Until pneu draws, the screen should show the off-white
   background with a faint grey p at its centre, in place of white or
   black. Then the list should appear with nothing jumping.
6. Do the same in Dark: a near-black screen with a faint p. A launch
   that shows the wrong scheme, or a stretched or offset mark, means iOS
   didn't match that link's media. A plain blank screen means it read
   no image: check the phone's model against the table.

## As built: pairing by QR

2026-12-21. The owner re-paired his iPhone and it went badly: `add`
printed the bare origin, but only the shell's page linked the manifest,
so an icon added from the origin opened the online list for good; he
typed the code in the browser, so the browser got the session (iOS seeds
a new icon's cookies from the browser's, docs/phone-local.md "The
design", and "pairing stays in the app" was never enforced); Continue's
303 went to `/`; and the shell's page in a browser said "The inbox opens
from the server", which read as broken. His rulings: a QR code carrying
the code, nothing typed on the phone but a tap; the six-digit number
stays at the terminal; a dependency where one is apt.

**The flow.**

1. `pneu phone add <name>` prints, once the daemon holds the pairing, a
   QR code of `https://<name>:<port>/#<code>` (the code in the fragment,
   which a browser never sends: not to the server, a log or a Referer),
   the URL as text, "Then type the number the phone shows here", and the
   bare origin with the code as text for a phone that can't scan; then
   that pneu holds the pairing in memory until the phone opens pneu from
   its new icon, so a restart before then means remove and add again.
   Its last line, once paired, says to open pneu from the new icon
   within ten minutes. No line is wider than 100 columns (the URLs stand
   on lines of their own); a QR code that can't be drawn prints neither
   the code nor its heading, and the link stands alone under "Open this
   link on the phone".
   The QR code is `rsc.io/qr` (level L, byte mode, mask 0), drawn by
   `cmd/pneu/phoneqr.go` in half blocks, two module rows a line, the
   four-module quiet zone included, black on white as 256-colour cube
   indexes 16 and 231 (no theme recolours them), so it reads in a dark
   terminal and a light one. `TestQRText` reads the drawing back,
   checks the format bits' BCH code and the quiet zone, decodes the data
   modules, and has `zbarimg` read it too when it is installed (a reader
   that shares nothing with the encoder); `TestPairingWords` decodes the
   code `add` printed.
2. **The pairing page** is the gate's for a record being paired, at any
   path, in any browser or the app, and every `phone.html` page links the
   manifest now (start_url `/phone/app/`, scope the origin), so an icon
   added from any of them opens the shell. `pair.js` reads a code from
   `location.hash` only if it is one in the code's alphabet
   (`fromHash`, either case, the dash optional), fills `#code`, and takes
   the fragment out of the address with `history.replaceState` whatever
   it held. Nothing is submitted: the user checks the code against the
   terminal's and taps Pair.
3. **Continue sets no session.** `POST /phone/pair/continue`, once the
   terminal has confirmed the number and that generation is live
   (`ContinueSet`), sets `__Host-pneu-handoff` (Secure, HttpOnly,
   SameSite=Strict, Path=/, Max-Age 600) to a fresh 256-bit handoff
   token and answers 303 to `/phone/app/`. The session token is minted
   at the code's entry and held in the daemon's attempt, as before; the
   terminal's confirmation carries only its hash over the control
   socket, as before; and the only answer that ever sets the session
   cookie is the handoff's exchange. The attempt keeps the hash of each
   handoff Continue made and when (at most four, oldest dropped: a double
   tap makes two, and whichever answer lands last is the cookie the
   browser keeps). A request that already carries the session gets the
   303 alone.
4. **The handoff page.** A navigation with no session but a live handoff
   cookie (`Handoff(id, token, false)`: one of the pairing's, within its
   ten minutes, the record paired with the session the attempt holds,
   the connection admitted as that record) gets the handoff page, two
   static blocks: `.in-browser`, shown: "This phone is paired. Tap
   Share, then Add to Home Screen, and open pneu from the new icon.";
   and `.in-app`, `hidden` in the markup: "Opening pneu…", the form to
   `/phone/pair/handoff` and an Open pneu button (for an answer that
   never came, or a page restored from the back-forward cache). Only
   `pair.js`, only when `navigator.standalone === true` (the Home Screen
   app), marks the root `data-app`, hides the first block, shows the
   second and sends the form, once. In a browser tab it does nothing,
   and with no script or no stylesheet the markup's default holds:
   nothing that could finish the handoff is pressable in a tab (no rule
   in `pair.css` sets a block's display; `TestPhonePairBlocks`). That
   check is against accident, a session left in the daily browser, not
   an attacker: anything that can run script in the origin can send the
   form. A dead handoff cookie gets the gate's signin page (step 10).
5. **The exchange,** `POST /phone/pair/handoff` (`PhoneOnly`, `Pairing`,
   `phone-pair`, `LocLocal`, `no-store`; same-origin and the listener's
   Origin like every phone POST; no session needed, an empty form):
   for a handoff cookie the daemon finds live, it sets the session
   cookie, expires the handoff cookie and answers 303 to `/phone/app/`.
   With the session already: the handoff expired and the 303 alone.
   Anything else (spent, expired, unknown, another record's, a malformed
   cookie, none, a form with any field) is one fixed 410, the signin
   page (step 10) with "pneu couldn't finish pairing here: the pairing
   was used already, its ten minutes are up, or pneu restarted.", with
   the handoff cookie expired. **A lost answer:** a handoff stays good, and
   gives the same session, until a request carrying that session is
   first seen (`SessionSeen`, called by the guard for every request
   with the session, Pairing routes included), which ends the pairing:
   the daemon forgets the attempt, and its handoffs are spent. So an
   app whose answer was lost (no cookie set) asks again from its icon,
   and once the app is in, a browser still holding a copy of the handoff
   cookie can't exchange it. Ten minutes bound it either way.
   A removal or re-pairing of the record drops the attempt (as before);
   a wake ends it (as every pairing in progress); a restart loses it;
   and once nothing can use it (its last handoff's ten minutes, or
   `AttemptTTL` from the code with no Continue) it is forgotten, at the
   latest by the listener's sweep, with the raw session token it held.
   What the user then sees is the gate, not the refusal: nothing sends
   the exchange once the handoff is dead. In a browser tab, the signin
   page's words; in the Home Screen app (a new icon whose handoff died
   before it was opened), the signin page's pairing form. The record is
   paired with a session no one holds: `pneu phone remove`, then `add`,
   and the code typed in the app (step 10).
6. **The clean start moves with the session** (docs/phone-local.md "As
   built: 1c"): the exchange, the first time it hands the session to a
   browser not carrying it, arms `Clear-Site-Data` through
   `ArmClearSite` (once while the record is live, as before); the 303's
   `GET /phone/app/` carries the new session and takes it on its 200. In
   a fresh icon there is no worker, so that GET reaches the server. An
   icon re-paired over its old shell (the code typed in the app as
   before) goes: Continue's 303 to `/phone/app/` is the old worker's to
   answer; that shell checks in, finds no session (the app holds only
   the handoff), retires (its registration, caches and mark) and goes to
   `/`; the gate there shows the handoff page, the app sends it, and the
   303's GET of the shell reaches the server, the worker gone, takes the
   arm and clears the rest (localStorage, the push registration);
   the shell then registers and records anew. `TestShellWorkerBrowser`
   drives exactly that in both engines.
7. **An old icon** (start_url `/`) goes on to the shell. The server marks
   the phone's page `data-launch` only for a GET of `/` with no query
   that the user started (`Sec-Fetch-Site: none`, a navigation) with the
   session, when there is a shell; `resume.js`, in the head after
   `triage.js`, replaces the page with `triage.SHELL_PATH` only when the
   root is marked and `navigator.standalone === true`. Server and script
   both, because neither knows enough alone: only the server sees that
   the user started the navigation (a link, the shell's way back to `/`
   and a retire's `location.replace('/')` are same-origin, never
   marked, so no loop, and the online list stays reachable from the
   shell's views, Later and Noise), and only the page knows it is the
   Home Screen app (a tab with an old session keeps the online list).
   It runs before the body is parsed and before any handler is on the
   page, so never under a finger. A notification's click that opens `/`
   from the Home Screen app goes on the same way, if iOS sends it as
   `none`. Offline an old icon can't start at all: its start page is
   `/`, online only; re-adding the icon is the cure.
8. **The shell's page in a browser** (`#fallback`, not admitted) is two
   static, mail-free blocks. `shell.js`, before anything else, marks the
   root `data-browser` when `navigator.standalone !== true` and stops;
   `shell.css` then shows `#in-browser`: "This phone is paired. Tap
   Share, then Add to Home Screen, and open pneu from the new icon. You
   can close this tab." with no link. Otherwise, in the app not admitted
   (a referrer from elsewhere, a rollback, a script that failed or never
   loaded) `#in-app` stands: "pneu couldn't start. Close it and open it
   again, or open the inbox online." with the link to `/`. The script
   chooses, not `@media (display-mode: standalone)`: that WebKit honours
   it for a Home Screen app is unmeasured here, the rig's WebKitGTK says
   `browser` always, and a script that failed must leave the recovery
   line, which only a default of `#in-app` gives.
9. **Words.** Every page names no browser ("this browser", "Tap Share,
   then Add to Home Screen": Safari and Chrome on iOS both have it); the
   owner's default browser is Chrome. The pairing pages are drawn in the
   phone's look (iOS's grounds, labels, type and pneu's accent). A page
   without a session can't link `phone-tokens.css`, so `pair.css` copies
   the six colours it uses, each beside the token it is (`--group` for
   the ground, `--card` for a field, `--fg`, `--l2`, `--sep`,
   `--accent`), and `TestPairColours` holds the copy to the tokens in
   both schemes. The owner rewords later.
10. **The signin page** (the gate's `signin` kind) is what a paired
   phone's navigation without a session and without a live handoff
   gets, at any path, and what a dead Continue or exchange answers on a
   paired record. It replaced the one-tap page ("Continue to pneu", a
   link that made a navigation another app started a same-origin one so
   the strict cookie rode along): since this flow a browser tab never
   holds a session, so in a tab that link could only loop, and its "pair
   again" signed out a working app. Two static blocks, as the handoff
   page's: in a tab (the shown block, and what a page with no script or
   no stylesheet shows) "This phone pairs through its Home Screen icon.
   Open pneu from the icon.", no link and no button; in the Home Screen
   app (the hidden block, shown by `pair.js` only when standalone) the
   pairing form itself, under "Run `pneu phone remove`, then `pneu phone
   add`, at the server, and type the code it prints here." The app gets
   it when its icon was added before Continue, its handoff expired, a
   wake or a restart ended the pairing, or it started without the
   browser's cookies (H1, below). A code typed there pairs the app in
   place: its Continue sets the handoff cookie in the app and goes to
   `/phone/app/`, whose handoff page, in the app, sends the exchange at
   once. Continue still never sets the session itself: the server can't
   tell the app from a tab (a tab's form post looks the same), so the
   one answer that sets a session stays the exchange the script sends
   only as the app, and the app pays one more round trip. Typed before
   `remove` and `add` (the record still paired), the form answers 409
   with the signin page again and "This phone is still paired at the
   server, so there is no new code yet."

**Unmeasured.** That iOS seeds an icon added from Chrome (or any browser
but Safari) with that browser's cookies: measured from Safari only
(docs/phone-local.md, "The design"). If an icon starts without the
handoff cookie, it shows the signin page's pairing form (step 10): run
`pneu phone remove`, then `add`, and type the code in the icon; the
handoff page then finishes in place. The QR code saves nothing then, but
nothing loops.

**What `pneu phone list` shows** of a pairing whose icon never came:
`paired`, as for one whose icon did. phones.json records the record
paired with the session's hash as soon as the terminal confirms the
number; whether that session was ever used is known only to the daemon,
in memory, until the attempt is forgotten, and is not asked for. The
sign is on the phone: the icon shows the signin page's form. The cure
is the same, `remove` then `add`.

**Checked, and how.** `TestHandoff` (internal/phone) runs the daemon's
states: fresh, a lost answer (two exchanges, one session), spent once
seen and not by another session, two presses each good and the oldest
past four gone, expired at ten minutes on the wall clock, unknown,
malformed and another record's, after a removal, a re-pairing, a wake
and a restart. `TestPairingEndToEnd` goes through the listener: Continue
sets only the handoff, the gate's handoff page, two exchanges, the inbox,
then a spent handoff refused. `TestPhoneHandoff`, `TestPhoneSessionSeen`,
`TestPhonePagesLinkManifest`, `TestPhoneShellGate`, `TestPhoneOldIconMark`
and `TestPairingArmsClearSite` (internal/web) hold the handlers; the
route is in `TestListenerRoutes`, and `TestPhonePostOrigin` and
`TestPhoneSessionRoutes` sweep it. `web/pair.test.js` runs `fromHash`
and the script in a `vm` (the fragment filled and taken out of the
address; the handoff sent only as the app, once); `web/resume.test.js`
runs `oldIcon`; `web/shell.test.js` holds the one mark a tab gets.
`TestShellWorkerBrowser` (Chromium and WebKitGTK) adds an old icon's
launch going on to the shell while a tab and the shell's way back stay on
`/`, the fallback's block for a tab and for the app, and the re-pairing
over an old shell above.

### Review fixes (2026-12-21)

The review of the first build (M1, M2, L1 to L7) and their fixes:

- **M1, dead ends.** The one-tap page is gone; the signin page (step 10)
  takes its place in the gate, in Continue's 410 on a paired record and
  in the exchange's refusal. A tab gets words alone; the app gets the
  pairing form. `TestPhoneGuard`, `TestPhoneHandoff`, `TestPhoneShellGate`
  and `TestPairingEndToEnd` hold it through the handler and the
  listener; `TestShellWorkerBrowser` sees both blocks drawn.
- **M2, the stylesheet as the only wall.** The in-app blocks are
  `hidden` in the markup and shown only by `pair.js` in the app; no rule
  in `pair.css` sets a block's display. `TestPhonePairBlocks` reads the
  served markup (no script run, no stylesheet applied): every form,
  button, field and link is inside a hidden in-app block, and `pair.css`
  sets display only on `form` and `button`. `TestShellWorkerBrowser`, in
  a tab, finds nothing pressable on the signin and handoff pages with
  their stylesheet and with it removed, and no exchange sent.
- **L1, the attempt outliving its handoffs.** Forgotten at its end
  (step 5), by any pairing call and by the sweep; a wake's lost pairing
  is named by a reload for `AttemptTTL` from the wake only (`pneu phone
  add`'s reload follows the confirmation at once and slept through the
  wake with it). `TestAttemptForgotten`. `list`: above.
- **L2, tests that held less than they named.** The handoff token is
  never the session token (`TestHandoff`, `TestPairingEndToEnd`); no
  secret reaches the log (`TestHandoffLogsNoSecret`); a handoff's ten
  minutes run from its Continue, not the code; Continue makes a handoff
  only for a connection admitted as the paired record; the old-icon mark
  needs a shell (`TestPhoneOldIconMark`); the guard reads four handoff
  cookies at most; Continue with the session is the 303 alone; resume.js
  replaces itself, run in a `vm` (`web/resume.test.js`); the pairing
  form is never sent by the script, its fake carrying a form; the QR
  tests read the colours (16 on 231) and the four-module quiet zone as
  literals of their own. `scripts/test --full` sets
  `PNEU_SHELL_BROWSER=chromium,webkit`, so the full run holds the
  forward's wiring and the shell's fallback CSS in both engines.
- **L3.** A form with a field is the one 410 too, with the handoff
  cookie expired.
- **L4.** internal/phone's comments name the exchange, not Continue, as
  what arms Clear-Site-Data, and the shell's GET as what takes it.
- **L5.** `pair.css` held to the tokens (step 9).
- **L7.** `add`'s words (step 1).
- **Not done: L6.** `SessionSeen` still takes `pmu` on every request
  with a session.
