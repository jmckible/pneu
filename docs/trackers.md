# Trackers: pixels, links and the image proxy

Design, 2026-12-13. Reviewed adversarially (Codex, 2026-12-13) before any
code but step 1's; the numbered notes (R1…) point at that review's
findings. Every step is built, and the proxy is whole (4d, 2026-12-14):
mail is fetched for once, by the server, when it arrives, on the desk
and the phone alike, and a message that arrived under the proxy opens
with no request to its sender.

## What a sender learns today, and what this changes

| | Today | After |
|---|---|---|
| That a message was opened, and when | Yes, unless the pixel is on a listed host or 3px/hidden (mailframe.js, hostile 38) | No. Images are fetched once, by the server, when the mail arrives |
| The reader's IP and browser | Yes, on every image | No. The browser talks to the app origin only |
| Who clicked | Yes, through per-recipient redirect links and parameters | Less: parameters stripped, self-describing redirects unwrapped. An opaque redirect still tells them |
| That anything was blocked | Nothing is shown | A chip on the message names who tracked |

The sender is the adversary, as in docs/actions.md. Every table below is
ours; nothing a message says about itself is shown as a tracker's name.

## Decisions

- **Filtering stays in the browser, in `postProcess`.** It is the only
  parser that agrees with the renderer. The server never decides what a
  message's HTML means; where it must guess (prefetch, below), a wrong
  guess costs a click or a wasted GET, never a leak or a request the
  reader's browser makes.
- **One table, one file: `web/static/trackers.js`.** Pixel hosts with
  names, parameters, unwrap rules, redirectors; sources and
  fetch dates inside it. Its first line is `Pneu.trackers =`, its last
  `;`, and what lies between is strict JSON: a script like any other
  under `/static/` (no new media type for the route table or the client's
  `Admit`, no fetch to await; R11), which the prefetcher decodes from the
  embed and node tests load. A Go test and a node test hold the framing.
  mailframe.js renders nothing without a table that validates.
  `RECEIPT_HOSTS` and `REDIRECTORS` move into it, HubSpot's numbered
  families written out.
- **A rule is added from evidence in the user's own mail** (`trackeval`,
  below), not from upstream lists: two of the three we drew on stopped
  changing in 2021 and 2022.
- **Opaque redirects are never resolved.** Following one is the click, and
  a GET can spend a magic link, confirm a subscription or unsubscribe. They
  stay labelled `(redirect)`.
- **After the proxy there is one image policy, on the desk and the phone:**
  `img-src <origin>/img/<account>/<gen>/ <origin>/part/<account>/<msgid>/ data:`.
  No scheme source anywhere, `remoteImages` and its `https:` are deleted,
  and a remote URL the proxy doesn't hold fails closed under CSP. Each
  prefix is built from exactly two validated, already-escaped segments
  that survive URL normalisation; one that isn't names nothing, on the
  desk too (today's desk fallback to all of `/part/` goes; R9).
- **Opening a message never causes a fetch to a host the mail chose,**
  once that message arrived under the proxy. `GET /img` serves the cache
  or 404. The server fetches at arrival (prefetch), or on a POST the page
  sends: when the reader asks, or by itself only for mail that predates
  the proxy or was evicted (Jordan's second decision).
- **Whether a message is new is Gmail's word, never the message's.** Its
  file time is Gmail's internalDate (lieer sets it; the attention engine's
  arrival rests on the same fact). The Date header is the sender's (R2).
- **What prefetch costs is stated, not hidden.** A message can make the
  server send a cookieless GET to any public https URL when it arrives,
  with nobody reading. Type checks come after the request, so they bound
  what is stored, not what was asked. That is what Gmail's own image proxy
  and Apple's do for every sender; the budgets below bound how much (R3,
  R4).

## 1. `scripts/trackeval <account> [N]`

ctaeval's twin and under its contract: real mail read-only, Chromium with
all network blocked, bodies over the DevTools pipe, tested on the fixture
only. It prints hosts, counts and parameter *names*, never a value, a path
or a subject:

- per image host: messages, images dropped by shape, listed or not, and
  whether the host also serves images that survived (a host that serves
  only dropped ones is a list candidate; one that serves both needs a path
  rule or nothing);
- per link host: messages, and the names of query parameters whose value
  parses as an http(s) URL (unwrap candidates);
- parameter names by how many senders use them (strip candidates).

AGENTS.md calls ctaeval "the one tool that reads real mail on purpose";
that sentence becomes two tools.

**As built.** `scripts/trackeval <account> [N=300]` prints one JSON
object: `messages`, `errors`, `blockedRequests`, `trackersMore`;
`imageHosts` (per host: `messages`, `droppedHost`, `droppedShape`, and
`kept`, the remote image URLs the frame would ask for or load, each once
a message: what it lists, `unmapped`, uncapped (`assemble`'s `listAll`,
which only trackeval passes), so through the frame's own traversal, and
a CSS comment or an `@font-face` adds nothing); `linkHosts` (per host of a
surviving http(s) link: `messages`, `links`, `urlParams`, parameter names
whose value decoded once is an absolute http(s) URL, with counts);
`params` (per name: `senders`, distinct From domains counted and never
listed, and `links`); each list at most 200 with a `…More` count. The
drops come from mailframe.js itself: `postProcess` records each removal
and `assemble` returns `trackers` (`{host, why: 'host' | 'shape'}`,
deduped, at most 64) and `trackersMore`, so a drop is counted once per
message. A hostname can itself identify the recipient (a subdomain made
for one person), so rare ones are aggregated: a host is printed only if
seen in 2 or more messages, a name only if it came from a `name=value`
pair, matches `^[A-Za-z][A-Za-z0-9_.-]{0,39}$` and 2 or more senders use
it; everything else is counted as `(other)`. Bodies are assembled as the
desk renders a message whose images the server hasn't fetched (no image
map) and then only parsed (DOMParser), never put in a frame. Since 4c
there is no remote-images option: `kept` was the remote URLs left in
img src and srcset, poster, background and CSS, and now leaves out a
`<source>`'s, an `<img>`'s srcset candidates but its first, an `http:`
URL and one over 2,048 bytes, none of which the frame loads or asks for.
Shared with ctaeval and under its contract (docs/actions.md, "Evaluating
it"): the extractor (internal/testmail/cmd/ctaeval, built as
`trackeval`), the wrapper's temp dir and process supervision
(scripts/evalrun.bash), and the local server and Chromium over the
DevTools pipe with all network blocked (scripts/evalbrowser.mjs). Code:
scripts/trackeval, scripts/trackeval.mjs; tests in trackeval.test.mjs
and internal/testmail/cmd/ctaeval/trackeval_test.go, on the fixture and
invented bodies only. `TRACKEVAL_CONFIG` overrides the config path.

### What it showed (2026-12-13)

500 recent bodies from each of two accounts, every one assembled without
error. Vendor-level facts only; the output itself stays out of the repo.

- **The host list did almost nothing: one match in 1,000 bodies.** Every
  other pixel went by shape. HubSpot Sales, the list's largest family,
  now sends from `hs-sales-engage.com`, which the list doesn't have.
- **Shape misses some.** Kit's open hosts (`open.convertkit-mail#.com`,
  `open.kit-mail#.com`) served images that were kept: a pixel with no
  declared size. Those need `drop` entries, and they are the case for
  the proxy, which doesn't depend on recognising anything.
- **Hosts that served only dropped images**, so `drop` entries: HubSpot
  Sales (`hs-sales-engage.com`), SendGrid (`ct.sendgrid.net`), Amazon SES
  (`awstrack.me`), Klaviyo (`klclick.com`), Postmark (`pstmrk.it`),
  Mailchimp Transactional (`mandrillapp.com`), beehiiv
  (`link.mail.beehiiv.com`), Substack (`eotrx.substackcdn.com`), Groove
  (`grvlnk.com`), Gong (`email-composer-webhooks.gong.io`), Google
  Analytics (`analytics.google.com`).
- **Hosts that serve content too**, so labels: Amazon, GitHub, Freshdesk,
  Intercom (`intercom-mail.com`), Front, Square, GetResponse, Bloomreach
  (`cdn.exponea.com`), Wix, Mailchimp (`list-manage.com`).
- **Links are mostly opaque.** In one account `utm_*` is on about 80 of
  3,500 links, while single senders' opaque redirectors carry hundreds
  each. Stripping is cheap and small; the honest gain is the label.
  Redirectors to add: `ct.sendgrid.net`, `awstrack.me`, `klclick.com`,
  `hs-sales-engage.com`, `pstmrk.it`, `grvlnk.com`,
  `link.mail.beehiiv.com`.
- **Unwrap candidates with volume:** Amazon's own click links (`U` on
  `www.amazon.com`), Amazon SES (`/L0/` on `awstrack.me`), Barracuda
  (`a` on `linkprotect.cudasvc.com`). Proofpoint's `urldefense.com`
  appears but encodes its target its own way; left labelled.

## 2. Say what was blocked

`postProcess` records what it removes (built with step 1: `trackers`,
`{host, why: 'host' | 'shape'}`). This step names them and shows them.

- The chip says what pneu did, not what the sender is: `blocked ·
  Mailtrack pixel`, `blocked · 3 hidden images`. A sender can reference a
  listed host without using the service, or a hundred invented
  subdomains; "tracked by" would be a claim a sender can forge (R16).
- Named services first, deduplicated by name; then unnamed hosts,
  deduplicated by host; eight shown, the rest a count. `name` comes from
  trackers.js only. A shape-only drop has no name and shows its hostname
  (no public-suffix list), through the text-only field renderer the `o`
  chip uses (capped, controls visible). Nothing of the message's reaches
  the app document any other way.
- It sits with the `o` chip in the message header, thread pane only: a
  list row would need the server to judge HTML.
- **Two kinds of entry, no path rules.** `{host, name, drop: true}`: the
  host serves nothing but pixels, so every image from it goes, whatever
  its shape (today's receipt hosts, and the senders' tools trackeval
  found serving only dropped images). `{host, name}`: a label for a shape
  drop on a host that also serves content, which removes nothing. A host
  matches itself and its subdomains; `#` in an entry is any run of
  digits, for the numbered families. Path rules are out: trackeval may
  not print a path, so one could never rest on evidence, and the shape
  rule already drops what they would.
- Held mail (spam, trash) reports the same way: the chip says what the
  message carries, whether or not images were asked for.
- The desk only, since 2026-12-21 (Jordan): the phone's header is too
  small for what can't be acted on. The pixels are removed there the same.

**As built.** `web/static/trackers.js` holds the table: `sources`,
`pixels` (`{host, name}`, `drop: true` on the receipt hosts and on
trackeval's pixel-only hosts), `redirectors`, and `strip` and `unwrap`
empty until step 3. It loads before mailframe.js everywhere (base.html,
app.js `loadMailFrame`, the hostile harness, the eval pages, which make
`Pneu` first). mailframe.js checks it as it loads (`checkTrackers`:
exactly the known keys, hosts at most one `#` and of a conservative
pattern, no label only `#`, names a short plain-text pattern, bounded
sizes, no duplicate host, at least one drop entry and one redirector)
and `assemble` throws without a valid one; actions.js's `redirector`
reads the same compiled table (`Pneu.trackerRules`). A match takes the
longest pixel entry, so `mandrillapp.com` is Mailchimp Transactional
and not a label, and of two as long the drop entry. An image's
candidates are its src, its srcset and its `<picture>`'s sources'; one
remote or refused for its host makes an invisible image a beacon. The
image goes with its own URLs recorded, but for those a `<source>` of its
picture names (compared resolved), which that source may still load;
its picture's sources go only once no image of that picture is left,
and only then are their URLs recorded (a visible image beside a hidden
one keeps the sources it loads, step 3). So nothing is reported blocked
that a surviving `<source>` of the same picture can still load. That is
as far as it goes: a visible image whose own src is the URL a removed
hidden one named still loads it, and the hidden one is still reported
(step 3's second review; no fetch is added, the report is of the image
removed). Each URL
is recorded once, and a picture's sources are classified once, at its
first image, so the pass is linear in images plus sources. A drop host
is recorded only where it would have loaded as an image (img, a picture
source with an image beside it, poster, `background` on the elements
that draw one:
`body`, `table`, `thead`, `tbody`, `tfoot`, `tr`, `td`, `th`, SVG
image, CSS); elsewhere the attribute goes silently. `trackers` entries
gain `name`; `blocked` (`blockedList`) groups the drops by name, then by
host, each with up to three hosts and an image count, eight entries at
most, with `blockedMore`, `blockedNamed` the named services in all, and
`blockedImages` the distinct image URLs removed. The chip (actions.js
`blockedChip`, app.js `setBlocked`) is a focusable span after the `o`
chip, drawn only when a service is named (Jordan's decision,
2026-12-13, built with step 3): its line names up to three services and
counts the rest, `blocked · Substack pixel` (one name, one image),
`blocked · A pixels`, `blocked · A and B pixels`, `blocked · A, B and C
pixels + 2 more`, and never counts images; a body that dropped only
unnamed images has no chip. On hover or focus a list over the top of the
body, no wider than the header and at most half the window tall,
scrolling inside: names as text, then each unnamed hostname a field as
the `o` chip draws one, with its count, then the overflow. Not drawn for
attachments in the viewer. Tests: web/trackers.test.js and
web/trackers_test.go (the framing), actions.test.js (the line and the
chip), hostile 72 and 74, `picture-linear` (a generated picture of
thousands of sources and images, its work counted) and
`app-blocked-sinks` (its list's computed `overflow-y` and a moving
`scrollTop`; app.js's own image control on a held thread page, since
4c, redrawing the header chip, a new node the same as the old). The fixture's Weekend
Reader issue carries a Substack pixel and an unnamed 1×1, so the chip
reads `blocked · Substack pixel` on the fixture.

## 3. Links

One pure function beside `appLink`, tested under `node --test`:

```js
// cleanLink(raw, table) → { url, stripped: ['utm_source', …], unwrapped: 'safelinks' | null }
// url === raw, byte for byte, when nothing applies.
```

The order is fixed (R14):

1. **Unwrap**, at most twice. A `param` rule applies only when the
   parameter occurs exactly once in the query and its value (an `after`
   rule: that one path segment),
   percent-decoded once, is an absolute `http:` or `https:` URL. Never
   `mailto:`, never a second decode, `+` left alone. Each result must pass
   the consumer's own checks (below) or the link stays exactly as it was.
2. **Strip**, from the final URL's query only, never its fragment, by
   text: split on `&`, drop the pairs whose name is listed, join the rest
   untouched. Re-serialising through `URLSearchParams` re-encodes the
   parameters that stay, which breaks signed URLs.
3. **Recheck** with the consumer's full checks, and store that URL. What
   is shown, what is rechecked at open and what opens are the one string.

- **The strip list is what the evidence holds:** `utm_*` (an entry is a
  name, or a prefix ending in `*`), stripped everywhere. Recipient
  identifiers (`mc_eid`, `_hsenc`, `mkt_tok`) didn't appear in 1,000
  bodies; when one does, it needs a `keepOn` list of its own vendor's
  hosts, where it is how a preferences or unsubscribe page knows who is
  asking. Not built until then.
- **Two unwrap shapes:** `{host, param}` (the destination is that query
  parameter) and `{host, after}` (it is the path segment after a fixed
  prefix, as Amazon SES writes it after `/L0/`). No rule for any host: a
  `url=` parameter is as often a share link's payload as a redirect's
  target.
- **Consumers.** A frame link: `LINK_OK` and `appLink`, in the link loop
  of `postProcess`. The declared action: actions.js runs its agreement
  checks on the URLs as the message wrote them, so two declarations that
  differ are still a disagreement, and only then cleans the one that
  won, through `declaredAction`'s own URL checks, which are stricter than
  `LINK_OK`. The heuristic, the hints and the open-time recheck read the
  frame's DOM, which already holds the cleaned link.
- Unwrapping gives the sender nothing: they could have written the
  destination themselves, and it meets the same checks.
- **Not plain-text bodies.** `textbody.go` linkifies in Go, so cleaning
  there is a second implementation of the table's semantics, and a
  text/plain URL is at least shown in full. Revisit if trackeval says it
  matters.
- A link the cleaning broke: Open in Gmail has the original.

**As built.** trackers.js's `strip` is `["utm_*"]` and its `unwrap` the
three rules: `{host: "www.amazon.com", param: "U"}`, `{host:
"awstrack.me", after: "/L0/"}`, `{host: "linkprotect.cudasvc.com",
param: "a"}`. A strip entry is a parameter name
(`^[A-Za-z][A-Za-z0-9_.-]{0,39}$`, trackeval's) or such a prefix ending
in one `*`, no entry twice, 64 at most. An unwrap entry is exactly
`host` and one of `param` (a name, no `*`) or `after` (one to eight
whole path segments of `[A-Za-z0-9_.~-]`, none starting with a dot,
between slashes), its host held to the pixel entries' rule, no host
twice, 64 at most. `checkTrackers` compiles them to `strip(name)` and
`unwrap(host)` (the longest matching rule), and `ParseTable` in
`internal/imgproxy` checks them identically though it uses neither, so
the two still accept the same tables (vectors.json gains a `good` list
of tables both accept beside `bad`).

`cleanLink(raw, rules, ok)` in mailframe.js returns `{url, stripped,
unwrapped}`, `unwrapped` the first applied rule's host entry, and `url`
is `raw` byte for byte when nothing applies. Only an absolute `http(s)`
link is cleaned: the host is `new URL`'s, and the path and query are the
raw text, so a link holding anything the parser would drop or encode
inside (a C0 or C1 control character, as ldURL refuses, or whitespace)
is left alone; leading and trailing ones, which the parser trims, go.
Each step is linear in the href (the trim and trailing dots by index,
never an end-anchored run). A `param` rule takes the query's
`&`-separated pairs, each name the undecoded text before its first
`=`; an `after` rule takes the one segment after its prefix. The value
is decoded once by `decodeURIComponent` (a throw is a failure, `+`
stays) and must start `http://` or `https://`, hold no C0 or C1 control
character or whitespace, parse, and pass `ok`. A second unwrap is tried on the
result; a third level is left as the second gave it. Where the rule
matches the host but its parameter or prefix isn't there, it doesn't
apply and stripping goes on; where it is there and the candidate fails
anything (the parameter twice included), the link is returned as
written, unstripped. Strip, then recheck with `ok`, or `raw`.

The frame's link loop cleans every `a` and `area` (`href` and SVG
`xlink:href`) that passed `LINK_OK` and `appLink`, with that same test
as `ok`, and writes the attribute only if it changed. `declaredAction`
compares `url` and `target` and duplicates as written, cleans only the
winner with `ok` its own `ldURL`, and stores what `ldURL` gives for the
result. The button heuristic, the hints and `o`'s re-check read the
frame's DOM, so they see the cleaned href without a change of their own
(read: the guess's `candidate`, `stillPicked` and the hint walk each
take the anchor's `href` attribute from the frame). trackeval reads the assembled document, so
it now counts what cleaning leaves: `utm_*` no longer shows in its
`params`. Tests: web/mailframe.test.js (`cleanLink`), web/trackers.test.js
(the table and matchers), actions.test.js (`declaredAction`),
internal/imgproxy `TestVectors`, hostile 73.

## 4. The image proxy

Replaces PLAN.md's Later entry. Four parts, in dependency order.

### 4a. The fetcher (`internal/imgproxy`)

The third thing that makes pneu talk to a host it didn't choose, after
lieer and one-click unsubscribe; modelled on `internal/unsub/oneclick.go`
(resolve once, vet every address, dial the pinned one) and
`internal/webpush/dial.go` (`controlPublic` at the socket).

- **The URL contract, on every hop, before DNS** (R6): unsub's `webURLOK`
  (no userinfo, no IP literal or address in disguise, a plain host),
  `https`, port 443, at most 2,048 bytes, and not a `drop` host or a
  redirector of trackers.js. Then every resolved address public
  IPv4, the dial pinned to it on a fresh transport, TLS for the URL's
  name.
- No proxy from the environment, no cookies, no Referer, no
  Accept-Language, no compression, one constant User-Agent.
- Redirects by hand, three at most: exactly one `Location`, resolved
  against the URL that answered, then the whole contract again. This is
  what closes the two gaps mailframe.js admits to: a public name that
  resolves to the LAN, and an accepted host that bounces to a tracker.
- A 200, not partial, whose bytes sniff (`http.DetectContentType`) as
  PNG, JPEG, GIF or WebP and whose header agrees. Never SVG. Bytes are
  stored as they came; the type served is ours, never the remote's
  header.
- **Budgets** (R4), counted per hop and for failures too, shared by
  prefetch and the POST: 8 MiB an image; 60 URLs and 24 MiB a message;
  four fetches at once, two a host; one deadline over DNS to body; and
  per account and overall, a requests-per-hour and bytes-per-hour ceiling
  (config). Past a ceiling, work is dropped, not queued: the message is
  recorded as scanned with those images unfetched, and they wait for a
  click.
- A URL and a host are mail content: never logged. Failures are categories
  (`refused-address`, `type`, `size`, `timeout`, `budget`…), as unsub's
  are.

**As built.** `ParseTable(trackers.js bytes)` gives a `*Table` (`Drop`,
`Redirector`) or none; `New(table, Limits)` a `*Fetcher`, one for every
account, refusing everything with `no-table` when the table is nil or is
not one `ParseTable` made. `Check(url)` is the contract alone, for the
POST's and prefetch's own vetting. `Fetch(ctx, account, budget, url)`
returns a `Result`: `Cat`, and on `ok` the bytes as they came and our
`Type`. `NewMessageBudget(urls, bytes)` starts from what the message has
used, and `Used()` reads it back for the index; its bytes include those
reserved by reads still in flight, so it is exact once the message's
fetches have returned. `DefaultLimits()` is 2,000 requests and 512 MiB an
hour an account, 4,000 and 1 GiB overall; a zero field takes its default,
and nothing in `internal/config` sets them yet. The categories are
`refused-address` (not https, not a plain DNS name, over 2,048 bytes as
given or as Go writes it, or an answer that isn't public IPv4),
`refused-port`, `refused-listed` (a drop host or a redirector),
`no-table`, `budget`, `busy` (the caller gave up waiting for a slot),
`redirect` (a fourth, or not exactly one `Location`, or one that is empty
or only a fragment), `partial` (a 206 or a `Content-Range`), `encoding`,
`size`, `type`, `http-4xx` and the like, and unsub's transport categories
(`timeout`, `tls`, `dns`, `connect`, `protocol`), named by
`unsub.ErrCategory`, exported for it with `unsub.WebURLOK`. Trailers are
headers no check has seen. An answer that declares them is `protocol`
before its status is looked at, a redirect included, and an image whose
body brings undeclared ones is `protocol` too. A redirect's body is never
read, so an undeclared trailer on one is never seen. The table matches
ASCII host names only; a host with any other byte matches nothing, which
is all the contract lets through anyway.

Each hop owns its connection. The fetcher dials the pinned address and
runs the TLS handshake itself, offering only `http/1.1`, under the fetch's
context and with its deadline on the socket, and hands the connection to
a transport made for that one request, which can get no other. The
connection reads nothing before the request is being written, so bytes a
server sends first never reach the line Go's transport logs them on. When
the hop is over (a redirect, a refusal, an error or the body read) the
fetcher closes the socket, before it releases the host slot, so Go's
transport never drains an unread body: nothing is read from a sender's
server after a fetch has given up its slot. The byte budgets count the
decoded response body. An answer's headers (16 KiB at most) and chunk
framing are not counted; beyond them, nothing the meter didn't count
comes over the wire but what the kernel and TLS had buffered.

Where the design was silent: a URL refused by the contract spends
nothing, so a message full of listed pixels doesn't starve its images,
and neither does giving up on a slot. Before waiting for slots a fetch is
refused with `budget`, spending nothing, if the message or an hourly
ceiling is already spent. Once it holds them, just before DNS, one atomic
admission spends one of the message's 60 URLs and a request of both
hourly ceilings, refusing if any request or byte budget is spent; so
anything that reaches DNS spends one of the message's URLs, a request is
counted in the hour it is made, and what another fetch spent while this
one waited counts. A redirect's hop is admitted the same way once it
holds its host slot, a request of both hourly ceilings but no URL of the
message: counting hops there would leave a newsletter behind a CDN
redirect half its images, and a message is still bounded at 240 requests.
Before that, once its target passes the contract and before it waits for
the host's slot, a redirect's hop is checked as a first hop is, less the
message's URLs: past an hourly ceiling or a byte budget it is `budget` at
once, with no wait and no lookup. A redirect's body is never read. No
byte is read without a reservation from the message's, the account's and
the overall budget at once, so concurrent fetches never overshoot one
together. With a declared length the read stops there: a length past what
is left is refused unread, and one that is exactly what is left succeeds.
With no declared length, a body that takes a byte budget's last byte is
`budget`, whether or not it ended there: the ceiling is strict and never
passed by a byte, only another byte would tell the end from more, and the
answer doesn't depend on whether the last chunk came with the end. A read
that finds a budget's last bytes reserved by another read in flight is
refused the same way. The hourly windows are fixed: an hour from the
first thing spent in each, and a refused attempt starts none. A rollover
makes a new window; a read's bytes belong to the hour that reserved them,
and what it doesn't use goes back to that hour's windows, never the
next's. The deadline, 30 seconds, starts once a fetch holds one of the
four overall slots and one of its first host's two; waiting for those is
bounded by the caller's context alone. A redirect's wait for its next
host's slot is inside the deadline. The overall slot is always taken
first and a host's is never held while waiting, so a redirect onto a busy
host can't deadlock. `Content-Type` must be exactly one header whose
media type is the sniffed one, so `image/jpg` is refused. An empty body
sniffs as text and is `type`. A fetched image is bytes whose first bytes
sniff as one of four types, not a validated image. Code:
`internal/imgproxy`; the shared host vectors are
`testdata/trackers/vectors.json`, read by its `TestVectors` and by
web/trackers.test.js.

### 4b. The ledger, the cache and the routes

**The ledger** (`$XDG_STATE_HOME/pneu/img/<account>`) outlives the cache
and is what says a message was handled (R1): the proxy's start time for
the account, written once, and one line per generation prefetched.
Eviction deletes bytes and never a ledger line, so an evicted message is
never prefetched again.

**A generation** is `sha256(message-id, sha256(the HTML part's bytes))`,
hex: the body the page will render, not the id a sender can reuse (R7).

**A message's state** is a function of the ledger and Gmail's time, not
of how far the prefetcher has got (R2), so opening a message a second
after it syncs can't race it:

| State | When | On open |
|---|---|---|
| `legacy` | file time before the account's proxy start | the page POSTs by itself |
| `evicted` | in the ledger, bytes gone | the page POSTs by itself |
| `pending` | file time after the start, not in the ledger | cache only; the control shows |
| `scanned` | in the ledger, bytes present | cache only; the control shows for what's unmapped |
| `held` | spam or trash, whatever else | nothing until the click |

**The cache**, `$XDG_CACHE_HOME/pneu/img/<account>/<gen>/`, 0700:
`index.json` (URL → n, type, size, or a failure category so a dead URL
isn't retried on every open) and files `0`, `1`…. An entry is written to
a temp name and renamed, then the index the same way; numbers are never
reused; prefetch, POST and eviction take one lock per generation. Per
message, nothing shared between messages. A size budget (config, 1 GiB)
evicts whole generations, oldest first.

```go
{Method: "GET",  Pattern: "/img/{account}/{gen}/{n}", Types: imgTypes, Dest: DestImage, Cache: CacheNoStore, Handler: handler((*Server).img)},
{Method: "POST", Pattern: "/img/{account}/{msgid}",   Types: jsonTypes, Cache: CacheNoStore, Handler: handler((*Server).imgLoad)},
```

- **`GET` never fetches.** `gen` is 64 hex digits and `n` a canonical
  decimal below the per-message cap, both parsed before any path is
  built; only a file the committed index names is served. The answer is
  the image class `/part` uses, one of the four types, no disposition,
  nothing of the remote's headers, never a redirect or a partial; an
  error is `text/plain` under `data`.
- **`DestImage` is enforced twice** (R10): the handler refuses any
  request whose `Sec-Fetch-Dest` isn't `image` before reading a file,
  and `Checker.Check` refuses a raster answer to any other destination,
  so a client's `Admit` holds a wrong upstream to it too.
- **`POST` is bound to the message** (R5). The account and message must
  exist; the body is JSON, at most 100 URLs
  and 64 KiB, with the generation the page rendered, which must be the
  message's current one. A URL is accepted only if it occurs in the
  entity-decoded text of that message's HTML part (or of the attachment
  part the request names) and passes the fetcher's contract. So the page,
  or a paired client, can ask only for what the message itself contains,
  within the same budgets. What that leaves an authenticated caller: the
  choice of *when* a message's own images are fetched.
- **`POST` answers within the default wait** (R12): it starts what the
  index lacks, waits a few seconds, and answers the map so far with
  `more: true` if work remains. Work in flight is coalesced, so asking
  again costs nothing; the page asks until `more` is false or a bounded
  number of times, then re-renders once.
- `/body` carries the state and the map, the way it carries `cids`:

```json
{"html": "…", "cids": {…}, "hold": false, "gen": "9f2c…", "state": "scanned",
 "images": {"https://cdn.example/logo.png": "/img/work/9f2c…/0"}}
```

Neither route is on the phone until 4d (below).

**As built.** `internal/imgstore` is the ledger (`ledger.go`), the index
(`index.go`, read strictly: `v` 1, `urls` and `used` required, each `n`
below 60 and unique, a raster type, a size of 1 byte to 8 MiB, a failure
a category word whose kind isn't unrecorded, at most 60 successes and
140 failures; anything else reads as no index; written without HTML
escaping, and never past the most those limits allow with every key's
byte escaped, which bounds the read too), the whole-occurrence
test (`occur.go`, a linear search, so a POST's cost is bounded by its
64 KiB), eviction (`evict.go`) and the loader (`store.go`: `Load`,
`Open`, `Maps`, `State`, `Newest`, `Gen`). `internal/web/img.go` is the
two handlers and `/body`'s fields; `Server.Images` nil is no store. The
daemon builds one `imgproxy.Fetcher` from the trackers.js this binary
embeds (`web.Static`) and the config's limits, and one store; a table
that doesn't parse leaves a fetcher refusing every URL with `no-table`,
a store that can't open leaves the routes 404. The client daemon builds
neither, and config refuses `images` beside `server`; each key is 0 (the
default) to 2^20 MB or a million requests. Where the design was silent:
a `GET` whose one `Sec-Fetch-Dest` isn't `image` (none, two, or any
other) is a 403, and one whose path isn't the canonical spelling of
what it parses to (an escaped segment) a 404; `HEAD` is served;
`Range` is ignored. An index that can't be read is no index, and its
generation's budget starts again; one that is there and couldn't be
read (an I/O error or a bad parse, not absence) is replaced as a unit
by the load that meets it, whether or not it starts anything: the
directory is renamed aside, as eviction does, and removed, and an empty
one made in its place (still `scanned`, nothing mapped), so a `GET`
that opened the old directory reads only the old files and no number
is given under an index a reader may hold. A dirty
index's unnamed files are removed at load and their numbers may be
reused: a number is never reused once a committed index has named it,
and only a named file is ever served or answered: an outcome whose
index write fails is dropped from memory and answered `retry`. Orphans
are swept at every load whose index reads or isn't there, not only a
dirty one. A URL no index could hold (empty, over 2,048 bytes, not
UTF-8) is answered `final`, unrecorded. A dirty index reserves what was
spent and the fetches in flight not yet admitted, never an admitted one
twice; so the count a crash leaves may be high by the fetches then in
flight (one refused before admission while another runs still counts:
telling them apart would take the fetcher reporting admission), never
low. Its bytes are what was spent and each fetch in flight at the most
one reads (8 MiB and the byte past it that tells a body is over),
within the 24 MiB, so a generation never spends more than its 24 MiB
across loads, a crash or a failed commit included. That is
conservative on purpose: a crash with three fetches in flight leaves
the generation's bytes spent, and it loads no more until it is
evicted. A POST that starts nothing writes nothing but what loading
the generation does (a sweep, a dirty index written back, an
unreadable one replaced). The store's context is the server's: its
fetches end when shutdown begins, nothing starts after, a worker checks
it immediately before it fetches, and a fetch so cancelled, begun or
not, is not recorded. A ledger is read once
per process and kept, and read under its lock; a second `start` line
reads as an unreadable start (`pending`). `Newest` reads at most eight files of a message, and
past that the file time is unreadable (`pending` once there is a start).
Eviction runs after each generation's last write, holding no generation
lock while it looks; a generation is measured again after each write (a
load's sweep, rewrite or replacement included) and each eviction, under
its lock, so no measurement is published after a later one.
`/body` for a message with no HTML body is unchanged (no frame, no
generation), and a POST without `part` for one is a 404. `screenshot`
gives its throwaway server its own `XDG_CACHE_HOME`.

### 4c. The frame

- **Classify, drop, then map** (R13). `imageURL` and the shape test run
  on the URLs as the message wrote them, exactly as today, and every drop
  happens first. Only then are the surviving remote URLs looked up in
  `images` and rewritten, in `src`, `srcset` and CSS `url()`
  (`rewriteCssCids` is the pattern). Mapped output never goes back
  through classification and never joins `ctx.parts`: an `/img/` path a
  message writes itself is a same-origin URL and is dropped as one (R9).
  The list of URLs to POST is the survivors that had no mapping, built in
  that same last pass, never while validating a declaration that may yet
  be discarded.
- What isn't mapped stays remote and CSP refuses it. Unmapped images are
  counted, as `remote` is today, and the click-to-load control becomes
  "load N images": it POSTs and re-renders into the same frame.
- HTML and Markdown attachments (viewer.js) use the same POST against
  their message and part, on a click, never by themselves.
- Hostile corpus (R17): `remoteImages` goes from the harness; the cases
  rendered with it (35, 38–41, 67) are re-pinned against the one policy.
  run.sh keeps its exact request-path assertions and gains: per-message
  image fixtures, no request to any other host, no `/img` path outside
  the case's own generation, no POST the case didn't ask for. Case 67's
  browser redirect stays as a case (an `/img` answer can't redirect; a
  remote one can't be reached) beside the fetcher's Go tests; prefix
  matching is tested with encoded slashes, percent signs, dot segments
  and a sibling generation, on both origins, in both engines.

**As built.** mailframe.js's `cspFor(origin, imgBase, partBase,
partsOnly)` names `img-src <origin><imgBase> <origin><partBase> data:`,
either prefix only when valid (`imgBaseFor`, `partBaseFor`: exactly two
segments of unreserved characters and `%XX` escapes that survive the URL
parser, the image base's second 64 lowercase hex), so an invalid part
prefix now names nothing on the desk too, and with `partsOnly` no image
base. `postProcess` classifies and drops as before, on the URLs as
written; its last pass, `mapImages`, walks the document once more and
rewrites what the map holds (`mappedPath`: an own property, an https URL
as written, at most 2,048 bytes, whose value is the base and a canonical
decimal) and lists the rest (`unmapped`), where a URL would load as an
image: `imageAttr`'s attributes, an `<img>`'s and a picture `<source>`'s
srcset, style attributes and `<style>` rules (rebuilt only when one
changed), never an `@font-face`; in CSS only a `url()`'s argument and an
`image-set()` or `-webkit-image-set()` candidate (`cssImageStrings`, one
pass, no expression), never a string that is text, as `content`'s is. A `<source>`'s candidates are mapped
where an image beside it would load them, and never listed; in a srcset
an unmapped remote candidate goes. `cssRemote` and `remote` are gone.
The page's half is `Pneu.mailImages` (`imgBaseOf`, the prefix every
value of the map names, ending in the generation, else none and nothing
mapped; `imagesToAsk`; `imagesLabel`; `imageBatches`; `keepFinal`). app.js
(`takeBody`, `startImages`, `loadImages`, `askImages`,
`syncImageControl`) keeps `/body`'s fields on the frame's state; a
`/body` without a valid `gen`, or any on the phone, paints with no image
base, asks nothing and shows no control. Held is the page's
`data-remote-images="click"`, `/body`'s `hold` or the state `held`. The
page paints once more only when an answer maps a URL its map didn't; an
answer is the generation's whole maps and replaces both, but a `final`
failure an earlier answer gave stays known for the generation, across
batches and repaints (`keepFinal`: one answered unrecorded is in only
its own request's answer), and a batch that fails after others
answered keeps what they answered (`askImages` rejects carrying it, and
the page and the viewer take it as an answer). A batch's 60 KiB is the
whole request's, its envelope at its largest. A failed ask, or a second 409, leaves the
control for another click, which starts again: its own 409 fetches
`/body` once more. Aborting the thread drops the asks. viewer.js
(`imagesAsk`) asks only from a server-rendered part link (`POST
/img/<account>/<msgid>` with `part`) and only on the desk; a 409 there,
on any batch of the action (the first's second batch included, its
generation learnt only from the first), drops the stale generation and
its maps, paints without them, and asks once more, naming none, once an
action. With 4c, `LEN_CSS` is `cssLength`
(`^(\d+(?:\.\d+)?|\.\d+)px$`) and `ATTRIBUTION` the function
`attribution` (a final colon by index; `schrieb` anywhere after the last
colon before it; else the trailing whitespace stepped over by index and
the fixed words anchored at the end), each tested against the old
expression inline on a table and random strings, and for time at
300,000 and 600,000 characters, which the old took quadratic and cubic
time over. What the corpus found: neither engine matches a path source segment by
segment. Chromium percent-decodes the whole path and compares it as a
string prefix, so `/img/personal/<gen>%2F0`, `/img/personal%2F<gen>/0`,
`<gen>/%30` and `<gen>/..%2F..%2Fstatus` pass the image source, and
`/part/personal/<msgid>%2Fx/1` the part source; WebKit admits fewer,
and decodes `%30` before the request. Each reaches the server as sent:
`GET /img` answers only the canonical path, so the image source admits
this generation's images alone; a part path is a route, so the part
source admits the parts of a message whose Message-ID is this one's
followed by `/`. Only a URL the frame holds is ever requested, and no
message can put one there (same-origin URLs are dropped before mapping,
mapped values are validated), so this is the second wall's width, not a
way in; 76 pins each engine's list. WebKit reports a ResizeObserver loop
as a frame's images arrive (mailframe.js sizing it) as a muted `Script
error.`; the harness's thread pages count it apart in WebKit alone, on
the checks where mapped images arrive, at most four, and note how many. Tests:
web/mailframe.test.js, web/viewer.test.js, trackeval_test.go, hostile
75–79, `picture-linear`'s mapped half, `app-blocked-sinks`, the
`page-images-*` checks and the re-pinned cases (README.md).

### Settled for 4b and 4c before the build (2026-12-14)

Where the two sections above were silent: the design the build was held
to, kept as written. Each section's "As built" says what exists, and wins
where the two differ.

- **Code.** `internal/imgstore` (new, stdlib only) is the ledger, the
  generation, the cache and its index, eviction, and the loader that
  coalesces work and calls `imgproxy.Fetcher`. It fetches nothing itself.
  `internal/web` gains the two handlers and `/body`'s fields.
- **Generation.** `hex(sha256(msgid ‖ 0x00 ‖ where ‖ 0x00 ‖
  sha256(content)))`, `where` the word `body` or an attachment's part
  number in decimal, `content` the bytes the server hands the page for
  that frame: `/body`'s `html`, or `/part`'s bytes for an HTML or
  Markdown attachment. So each frame has a generation, a cache directory
  and a budget of its own, and two attachments of the same bytes don't
  share one. A Message-ID never holds NUL (`Server.message`).
- **Ledger file.** `start <unix seconds>` once, then one line of 64 hex
  per generation; append-only, 0600 in a 0700 directory. A torn last line
  is cut off when the file is opened for writing, before anything is
  appended after it. A start that is there and can't be read is not no
  start: the account's messages are then `pending`. 4b builds reading and
  writing; nothing but tests writes until 4d, so every message is
  `legacy` or `held`.
- **State.** `held` if spam or trash. `legacy` if the account has no
  start, or every file of the message is older than it. A message with a
  start and a file time that can't be read is `pending`, never `legacy`:
  the newest file decides, where attention's arrival takes the oldest,
  because here the failure to avoid is a fetch at open for mail that came
  under the proxy (a reused Message-ID beside an old file). Older is
  strictly before: a file at the start's own second came under the proxy,
  and 4d prefetches from `>= start`. Then the ledger: in it with an index
  on disk `scanned`, without one `evicted`; not in it `pending`. Only a
  directory that isn't there is `evicted`; an index that is there and
  can't be read is `scanned` with nothing mapped, and the next POST
  replaces it. So 4d commits an index, an empty one if need be, before a
  generation's ledger line: a pass that fetched nothing for want of
  budget must not read as evicted and load at open.
- **Index.** `{"v":1, "urls": {"<url>": {"n":0,"type":"image/png","size":1234}
  | {"fail":"<category>"}}, "used": {"urls":3,"bytes":4096}}`. `n` is
  below `imgproxy.MaxURLs`, since a file is written only for an admitted
  URL. `used` is what `NewMessageBudget` starts from: the 60 URLs and
  24 MiB are the generation's for as long as its index lives. It is
  exact only when the generation's fetches have all returned
  (`MessageBudget.Used()`), so before a batch is started the index is
  written with `used.urls` raised by the batch's size and `"dirty": true`,
  and when the last fetch returns with the exact figures and no `dirty`.
  A dirty index at load is one a crash left: its URLs stand as reserved,
  its bytes are the larger of what it says and what its entries sum to,
  and a file no entry names is removed. The hourly ceilings are the
  process's and start again with it. A success is always recorded (there
  are at most 60); failures are recorded only while there are fewer than
  140 of them, and past that answered and not recorded.
- **Three kinds of failure.** *Final*, about the URL or its answer, never
  asked again while the index lives: the three `refused-*`, `redirect`,
  `partial`, `encoding`, `size`, `type`, `http-4xx`. *Retry*, recorded
  and tried again only when a POST names the URL again: `timeout`, `tls`,
  `dns`, `connect`, `protocol`, `http-5xx` and any other status. *Not
  recorded*, they say nothing of the URL, answered `retry`: `budget`,
  `busy`, and `no-table` wherever it comes from, `Check` included.
- **`/body`** on the desk gains `gen`, `state`, `images` (URL → path, the
  successes) and `failed` (URL → `"final"` or `"retry"`). `held` sends
  both maps empty, whatever the cache holds: nothing until the click. On
  the phone listener none of the four is sent until 4d.
- **`POST /img/{account}/{msgid}`.** Body `{"gen": "<64 hex>", "part": n,
  "urls": [...], "auto": bool, "retry": bool}`, strict: one JSON value,
  no unknown field, at most 64 KiB and 100 URLs, each a string of at most
  2,048 bytes. Without `part`, `gen` is required and must be the body's current generation, or
  409 and the page fetches `/body` again. With `part` the first ask can't
  know the generation, so `gen` is optional, checked if given, and the
  answer names it. `part` must be one of the message's attachments as the
  thread page lists them (`analyze`'s, never the body's own part, which
  would be a way round the body's `gen`), of a kind `partView` gives
  `html` or `markdown` for, by the effective type the page used. A URL is
  taken only if it occurs in that content, as written or with entities
  decoded once (`html.UnescapeString`; a `<style>`'s text reaches the
  page undecoded), and the occurrence is whole: preceded by the start, by
  whitespace or by one of `"'(`, followed by the end, by whitespace or by
  one of `"')`. The rule bounds the caller, not the sender: whatever it
  lets through, the sender could have written as an image. It refuses an
  unquoted attribute's URL and a srcset candidate hard against a comma,
  which then don't load. One that doesn't occur is answered `final` and
  not recorded: the index holds only what the message holds. One that
  occurs and fails `Fetcher.Check` is recorded final. The rest: a success
  or a final failure in the index is answered from it; a `retry` failure
  is started again only when the request says `retry`; anything with no
  entry and not in flight is started. `auto` is the page saying nobody
  clicked: the server works out the state again and, unless it is
  `legacy` or `evicted`, starts nothing and answers what it has, so a
  message moved to trash between `/body` and the POST isn't fetched for.
  Both flags are the caller's word, and worth that: they keep our own
  page honest across a race and a poll, and bound nobody else.
  Fetches run under the server's context, not the request's; the handler
  waits three seconds and answers `{"gen", "images", "failed", "more"}`,
  the generation's whole maps, `more` true while a URL it was asked for
  is in flight. Past 256 fetches queued in the store a URL is answered
  `retry`, unrecorded. 404 for an unknown account, message or part, 400
  malformed, 413 too large, each `text/plain` under `data`. The handlers
  log a category at most: never the request's body, a URL or a fetch's
  error. The maps' keys are the message's own URLs, which the page holds
  already in `html`; these two authenticated JSON answers are the only
  place one goes.
- **What an href leaves.** A link's URL occurs in the content too, so an
  authenticated caller can have the fetcher GET it, cookieless. Accepted:
  the page's own script can already fetch any URL (the app CSP names no
  `connect-src`), a paired client's user is the same user, and binding
  the POST to a tokenizer's reading of the HTML would make a URL the
  tokenizer misses unloadable for good.
- **`GET /img/{account}/{gen}/{n}`** opens the generation's directory
  once (`os.OpenRoot`) and reads the committed index and the file it
  names through that handle, so an eviction and a reload under the same
  name can't put another file behind an old index. It serves under the
  `part-sandbox` class with the index's type and length, whole: no
  `Range` is honoured, no validator is sent; a file whose size isn't the
  index's is a 404. It takes no lock. `DestImage` in `Checker.Check`: an
  answer below 400 is exactly a 200 under `part-sandbox` with one of the
  four raster types to an image destination, with no `Content-Range`;
  `data` answers only its errors, as on `/part`. So a wrong upstream
  can't answer a navigation with a 200 of text either.
- **Eviction.** The store sums the cache at startup and after each write;
  over the budget (`images.cacheMB`, default 1024) whole generations go,
  oldest index first, never one with a fetch in flight: renamed aside
  under the generation's lock, then removed.
- **config.json** gains `"images": {"cacheMB", "requestsPerHour",
  "mbPerHour", "totalRequestsPerHour", "totalMBPerHour"}`, each optional,
  a server's only. They size the cache and set `imgproxy.Limits`, nothing
  else.
- **The frame's options.** `remoteImages` goes; `images` (the map) and
  `imgBase` (`/img/<account>/<gen>/`, validated as `partBase` is, 64 hex
  in its last segment) arrive. A mapped value is used only if it is
  `imgBase` followed by a canonical decimal; anything else is unmapped.
  `assemble` returns `unmapped`, the distinct surviving `https` URLs with
  no mapping, in document order, 100 at most, in place of `remote`. A
  survivor that isn't `https`, or is over 2,048 bytes as UTF-8, is never
  listed and never loads. A URL is mapped and listed only where it would
  load as an image: an attribute `imageAttr` says is one, an `<img>`'s
  srcset, and `url()` in CSS that survived the filter, its comments set
  aside. A `<div src>` asks for nothing. An overridden declaration's URL
  is still asked for: one GET inside the budgets, as 4d's tokenizer will
  also spend. In a srcset, `cid:`, part and `data:` candidates stay as
  today; a remote one stays only when mapped, and is listed only as the
  first of an `<img>` whose own `src` isn't a remote URL (the lazy-load
  shape: a `data:` placeholder beside the real srcset). A `<source>`'s
  are never listed.
- **The page.** The control counts `unmapped` less the `final` ones:
  "Load 1 image", "Load N images". For `legacy` and `evicted`, and never
  where the page itself was rendered held (`data-remote-images="click"`),
  the page asks by itself, with `auto`, for those with no entry in
  `failed`. A click asks for every counted URL with `retry`. Either way
  the URLs go in batches of at most 100 and 60 KiB of JSON; while an
  answer says `more` the same batch is asked again, without `retry`, up
  to five times; then the page paints once more if the map grew. The
  phone's frames stay parts-only, with no control, until 4d.
- **Declined at the design review.** A message that writes one of its
  own parts' paths literally still loads it without a `cid:` (it is in
  `ctx.parts`): the sender learns nothing from a part of its own message,
  and that was so before the proxy.
- **With 4c, two of the four expressions step 3 left** (Codex read all
  four): `LEN_CSS` is quadratic on a `width:` of many digits before a
  `var()`, with no cap on a body, and takes `LEN_ATTR`'s disjoint
  alternatives; `ATTRIBUTION` is cubic inside its 400 characters and is
  rewritten. `CSS_STRING` with `CSS_OPAQUE`, `substituteSans` and
  `FORWARD` are linear and stay.

4a to 4c ship without 4d, on the desk only: every message is `legacy`
until an account has a proxy start, so every image loads through the
server at open. The sender still learns the open's time, nothing else.

### 4d. Prefetch at arrival, and the phone

- **Starting it** writes the account's proxy start to the ledger. From
  then, a message Gmail received after that moment is `pending` until
  prefetched and never loads by itself.
- **The queue.** `OnSynced` only enqueues the account; a single worker
  (bounded queue, dropped when full, re-found on the next sync) does the
  work, so a sync never waits on a fetch. Per account: messages not in
  spam or trash whose file time is after the proxy start and whose
  generation isn't in the ledger. Not only the inbox: mail a filter
  archives would otherwise be `pending` for ever.
- **Finding URLs without building a tree** (R3). No sanitizer on the
  server, by rule, and no DOM: a tag tokenizer, not a regex, and the
  standard's own. Markup is read by `golang.org/x/net/html`'s
  `Tokenizer` (the HTML standard's tokenizer states, its whole
  character-reference table and its attribute rule) and CSS by
  `github.com/tdewolff/parse/v2/css`'s lexer (CSS Syntax 3's tokens);
  what is ours is only which tokens the page would load. It skips
  comments, `script`, `textarea`, `title`, `template` (nesting counted,
  since the tokenizer doesn't treat it as raw text), `noscript` and
  `xmp`, and takes `https` URLs only from `img[src|srcset]`,
  `video[poster]`, `[background]`, `style` attributes and `<style>`
  text (`url(…)`), entity-decoded (not `source[srcset]`: see "Settled
  for 4d"). Never an `href`. A tag the input ends inside (an
  unterminated quote included) gives nothing, as in a browser. Where
  the tokenizers can't match the browser's parse, the scan declines:
  fewer URLs or the scan's end, never more. A miss waits for a click;
  an extra would be a fetch the page never makes. (Until 2026-12 this
  was a hand-written scanner, when the rule was stdlib only.)
- It skips trackers.js's `drop` hosts and redirectors (the
  fetcher's contract does), so a read-receipt tool sees no open at all.
  An unlisted pixel is fetched once at arrival and never again: the
  sender learns the mail reached a client that prefetches, not whether
  or when it was read.
- The ledger line is written when the pass for a generation ends, fetched
  or not, budget or not.
- **The phone comes here, not at 4c** (R8). Before prefetch, images on
  the phone would be an open signal the phone doesn't give today. With
  it, both `/img` routes gain `Phone: true`, and the rule in AGENTS.md
  and docs/phone.md ("parts-only… no click-to-load") is rewritten in the
  same commit to the one policy above: this message's parts, this
  generation's images, `data:`, never a scheme source, and the "load N
  images" control. docs/phone.md's threat model for an HTTPS origin is
  amended with it: nothing in the policy names a host but the
  listener's own.

### Settled for 4d before the build (2026-12-14)

Where the section above is silent, or where building it showed a hole:
the design the build is held to, after its design review (Codex,
2026-12-14; the notes D1… point at that review's findings). It wins over
the bullets above where they differ, and each difference says why.

- **One rule over the rest: a pass fetches for a message only the first
  time a pass sees it, and only if it is then `pending`.** notmuch can
  say what changed (`lastmod`), not what arrived, and a tag write is a
  change: reading a message marks it read. So "not in the ledger" alone
  would let a message a pass once failed on, or one held as spam at
  arrival, be fetched for when the reader next touches it, which is the
  open's time by another road. The ledger therefore gains a second line,
  `seen <64 hex>` (`sha256` of the Message-ID): a pass has claimed this
  message, whatever comes of it. **The claim is written, and synced,
  before anything is fetched for the message** (D1), and a seen message
  is never looked at again. A claim that can't be written ends the
  account's pass there, with nothing fetched for that message and the
  cursor where it was. So a crash, a shutdown or a failed write leaves
  the message it was working on claimed and `pending`: the control, a
  click. An older build ignores the line.
- **What a fetch's time tells** (D3). A pass follows a sync, and a sync
  follows the timer (every 30 seconds), Google's push, or the reader
  opening or focusing the app. So a sender who watches the fetch learns
  when a sync ran after the mail reached Gmail, and for mail a pass was
  late to (a backlog, a listing that failed, a restart) that can be the
  moment the app was opened. It is never a function of which message
  was opened: a push that only carries our own tag writes kicks nothing,
  and a seen message is never fetched for again. Accepted, and inherent
  in fetching at arrival when arrival is the sync.
- **Starting it** (Jordan, decision 6): by itself. Before the worker
  runs any pass it writes `start <now>` for every account that is ready
  and has none, so one account's long pass doesn't leave another without
  its start (D8); an account that becomes ready later gets its start
  before the next pass of any account. Ready is the account's first
  pull completed (`Server.readOnly`'s test). Mail that came before the
  start is `legacy`, as it is today, however long the start took to be
  written. A start that can't be read stays unreadable: no pass, every
  message `pending`. No command, no config key.
- **A ledger write that fails is uncertain, not absent** (D7):
  `appendLine` can have written a whole line before its sync failed. So
  after any failed append the store reads the file again under its lock
  and takes what it says (a start that is there counts, a second is
  never appended, a file it then can't read is `bad`: `pending`), for
  `start`, `seen` and generation lines alike. Memory is what the file
  says before the next answer.
- **Code.** `internal/prefetch` (new): the queue, the worker, the pass
  and the tokenizer (`scan.go`, over x/net/html's and tdewolff's
  tokenizers since 2026-12; stdlib only before). It fetches nothing and
  runs no notmuch itself: mail comes through an interface `*web.Server`
  implements (the body it hands over is `analyze`'s, the bytes `/body`
  sends, so the generation is the page's; it reads through
  `notmuch.Account`, never `Server.message`, which logs a Message-ID and
  an error), and the cache through `*imgstore.Store`, which gains
  `Prefetch`, the `seen` lines and the cursor. `cmd/pneu` wires it
  beside the store; a client daemon and a server whose store didn't open
  have none.
- **The queue.** One flag per account and one worker for all of them.
  `Kick(account)` sets the flag and never blocks; a kick during the
  account's pass leaves it set, so the pass runs once more. That is the
  bounded queue, with nothing to drop. Kicked at the daemon's start for
  every account, and from `OnSynced` for a sync, a pull, or a push whose
  pull brought something (`r.Changed`): never for a push that only
  carried our own tag writes, so a keystroke starts no pass. The worker
  runs under the server's context and is joined at shutdown, before the
  store closes; a panic in a message's step is recovered there and
  counts as a failed try.
- **The cursor** is the account's notmuch revision (`uuid` and
  `lastmod`) as read before a pass listed its messages, kept by the store
  in `<StateDir>/.at/<account>` (0600 in a 0700 directory, temp and
  rename, `O_NOFOLLOW`; `.at` is no account's name). A pass lists the ids
  with `lastmod:<cursor>..`, spam and trash included. With no cursor, one
  that doesn't parse, one of another database (`uuid`), or one ahead of
  the database's revision (D9), it lists every message: a sweep, which
  costs notmuch reads and fetches only for unseen mail that came under
  the proxy. So the first pass after the start is a sweep, and there is
  no ordering between writing the start and reading a revision to get
  wrong. The cursor moves only when the pass got through its whole list;
  a pass ended by shutdown, a claim that couldn't be written, or a
  notmuch failure while listing leaves it, and the next kick lists again
  (what was claimed is seen).
- **A pass** lists its ids, drops the seen ones with no notmuch call,
  and reads the rest's headers a hundred ids to a call (an id the answer
  lacks is gone: skipped). Then, per message, in this order:
  1. Its files' newest time (`imgstore.Newest`), readable and before the
     start → skipped, unclaimed: old mail whose tags change costs a
     stat, and the ledger doesn't grow with it.
  2. Otherwise it is **claimed** (`seen`, synced), and that is all for:
     a time that can't be read (the page calls it `pending`; a pass that
     can't say it arrived under the proxy doesn't invent that it did),
     and spam or trash by the headers' tags. Held messages are claimed
     for the whole list before any message is fetched for, so the
     window in which a reader could take one out of spam ahead of the
     pass is the listing, not the pass's fetches (D2).
  3. The rest are read whole, one at a time. **One observation
     decides** (D9): the newest time of that read's own file list, and
     its tags, are what the state is worked out from, by the function
     `/body` uses, handed that time and not left to read it again. A
     time now unreadable or before the start, a message now held, no
     HTML body, or a generation already in the ledger (`scanned`,
     `evicted`) → nothing more. `pending` → `Store.Prefetch` with the
     tokenizer's URLs, straight after that read.
  A step that fails (notmuch, the store) is tried once more at the end
  of the same pass and then left: claimed, `pending`, a click.
- **A write of ours that takes a message out of spam or trash claims it
  first** (D2): beside `Server.quiet`, before notmuch has the write, an
  undo included, the ids it un-holds are marked seen if they aren't. So
  a message that was held when it arrived and that no pass had reached
  is not fetched for because the reader rescued it. If the claim can't
  be written the tag write goes ahead and a fixed line is logged. What
  this doesn't cover is a tag changed outside pneu (Gmail's own page)
  before a pass saw the message: a pass has only the tags it finds, and
  takes a message it first sees out of spam as one that arrived so.
- **`Store.Prefetch(ctx, account, gen, content, urls)`** is a `Load`
  that starts, without `retry`, and waits, holding no lock, for every
  call it started or joined to return, not three seconds, a start that
  failed included (D15): the same
  `start`, the same occurrence test against the content, the same
  coalescing with a POST's work, the same budgets and `MaxQueued`. Then,
  under the generation's lock and without letting it go: it commits the
  index, always (an empty one when nothing was admitted), synced with
  its directory, and writes the generation's ledger line. Eviction
  renames a directory only under that lock, so it can't come between
  the two (D4: a reference alone doesn't stop `evict`); one that came
  before finds the generation empty in memory, and the commit writes
  that. The cache is measured under that lock too, so no older
  measurement is published after a newer one; eviction runs only after
  the lock is let go. **No line** if shutdown began before the calls it
  waited for returned, if the commit failed, or if any call it waited
  for ended in a storage failure (a file or an index that couldn't be
  written: `run` marks the call so, apart from `budget`, `busy` and a
  full queue, which are not errors; D6). A shutdown that begins after
  that last check, during the commit or the append, may find the line
  written, and it is a true one: the index it follows is committed. A
  ledger write that fails is D7's: it is an error, and a line the failed
  append left (whole, its sync failing) is what the file says and
  stands. What a budget, a full queue or `busy` left unfetched waits for
  a click, and the line is written. A click's retry that starts while
  `Prefetch` waits is its own call and doesn't hold the line up.
- **`State` looks under the generation's lock** (D5). An unreadable
  index is replaced by renaming its directory aside and making an empty
  one, and between the two the directory isn't there: `State`, which
  reads that as `evicted`, takes the generation's lock for the look, so
  no answer is given from inside a replacement. Before 4d nothing was in
  a ledger and this couldn't matter. A replacement that dies between the
  rename and the new directory does leave a recorded generation with no
  directory, and it then reads as `evicted`, as its bytes are in fact
  gone. Accepted.
- **What a message's state is while its pass runs:** `pending`, until
  the ledger line. `/body` sends what the index has committed so far
  (it is `dirty` then), so an open mid-pass paints the images already
  kept. The page asks by itself for `pending` too, with `auto` (Jordan,
  decision 7): the server starts nothing for `auto` unless the state is
  `legacy` or `evicted`, so this ask only joins the pass's fetches in
  flight (`more` while one it named is running) and the page paints once
  more when they return. It is a bounded join, the page's existing
  bound: one ask and up to five more per batch while an answer says
  `more`, three seconds each (D12): with nothing in flight the answer is
  immediate, and past the bound the control stays and a fetch that
  returns later shows at the next open. A click then is a POST like any
  other: it joins what is in flight, starts what has no entry, and the
  pass, when it comes to the message, finds those entries and starts
  nothing twice. This is piece 2's change to app.js (`startImages`), on
  the desk and the phone; the handler is unchanged.
- **The tokenizer** (`prefetch.URLs(html) []string`): one forward pass
  over the bytes, no regular expression; at most 100 distinct URLs, in
  document order, the scan ending at the hundredth. It aims at what the
  page's control would ask for (`unmapped`, 4c), so a message a pass
  handled opens with no control. Since 2026-12 the reading is the
  libraries' (R3): `golang.org/x/net/html`'s `Tokenizer` for markup and
  `github.com/tdewolff/parse/v2/css`'s lexer for CSS, both single
  forward passes (D14's "every cursor only advances" is now theirs;
  `TestURLsLinear` times sixteen times the input against the input on
  the shapes that would make a rescanning tokenizer quadratic, the best
  of five runs a size and three tries before it fails). As
  built first it was a hand-written scanner under the stdlib-only rule,
  which declined any value it couldn't decode for certain; the
  differences are noted below.
  - Markup is the HTML standard's tokenizer: comments (ended by `-->`,
    `--!>`, or the abrupt `<!-->` and `<!--->`), `<!…>` and `<?…>`
    bogus comments, tag and attribute names ASCII-lowercased, the first
    of a repeated attribute kept, an end tag's attributes read and
    given nothing (D11). `script` (with its escaped `<!--<script>`
    states), `style`, `textarea`, `title`, `noscript`, `xmp`, `iframe`,
    `noembed`, `noframes` and `plaintext` are text to their end tag or
    the input's end, and only `<style>`'s is read, as CSS. `template` is
    not raw text to a tokenizer: everything from a `<template>` to its
    matching `</template>` is skipped, nested ones counted. A tag the
    input ends inside (an unterminated quote included) gives nothing,
    as in a browser; an unterminated comment or raw-text element runs
    to the end, and a `<style>`'s text is read only once its end tag
    comes. (Before: `--!>` didn't end a comment, and a nested template
    ended at its first end tag.)
  - **Where only a tree builder could tell, the scan ends** (review of
    the library build, 2026-12): at `<svg>` or `<math>` (foreign
    content: CDATA, a self-closing `<style>`, raw text that isn't), at
    `<noscript>` (the frame's parser has scripting off, so it is
    markup, and a table inside can swallow its end tag), at `<select>`
    (whose parse ignores or moves what is inside it), and at any
    `<script>` whose text holds `<!--`: x/net/html v0.65.0 leaves the
    escaped state on `<` and anything but `/` or a letter, where the
    standard stays escaped, so it can end such a script early
    (TestURLs's "escaped script" cases hold the input; they go when
    x/net fixes it). Each was an extra before: the old scanner also
    read `noscript` as raw text.
  - **A value is decoded as the standard decodes an attribute** (D10):
    the tokenizer's `TagAttr`, the whole named-reference table with the
    attribute rule (a legacy name without its `;` and followed by `=`
    or a letter or digit stays as written, so `&timestamp=` is not
    `×tamp=`), numeric references with or without `;`, `0` and
    surrogates and past U+10FFFF as U+FFFD, 0x80 to 0x9F by
    windows-1252. Then ASCII whitespace is trimmed, and the URL rules
    below hold whatever a reference made (a control or whitespace
    inside is not taken). A `<style>`'s text is not decoded. (Before:
    only `&amp;`, `&quot;`, `&apos;`, `&lt;`, `&gt;` and printable-ASCII
    numeric references with their `;` were decoded and any other
    reference declined the candidate, because the stdlib exports no
    table; such a URL is now taken as the page sees it, and still
    passes `start`'s occurrence test or isn't fetched.)
  - Taken, when the value starts with `https://` (ASCII, any case), is
    at most 2,048 bytes of valid UTF-8 and holds no ASCII whitespace or
    control: `img[src]`; an `img`'s first `srcset` candidate, only when
    its `src` is absent or not remote (not `https://`, `http://` or
    `//`: the lazy-load shape); an `<image>` as an `img`, as the parser
    makes it; `video[poster]`; `background` on `body`,
    `table`, `thead`, `tbody`, `tfoot`, `tr`, `td`, `th`; and `url(…)`
    in a `style` attribute and in `<style>` text. Never an `href`, never
    a `<source>` (the bullet above listed it; the page as built never
    asks for one, and its picture shows the image's own `src`), never
    an `image-set()` string.
  - CSS (D11), over the lexer's tokens: comments and strings are
    tokens, so a `url(` in either gives nothing. An at-rule's prelude,
    from its `@` to its `{` or `;` (or a `}` it didn't open) outside
    every bracket it opens, gives nothing (`@import`, `@namespace`), and
    an `@font-face` block is skipped to its closing brace. A declaration
    whose property starts with `--` gives nothing: the page asks for a
    custom property's URL only where it is used. A url token is `url(`,
    any case, not part of a longer name; its argument quoted or bare; a
    bare one with whitespace, a quote or a parenthesis inside is a bad
    URL, which gives nothing and, as the standard says, runs to the next
    `)`; one holding a backslash is not taken. A quoted argument the
    text ends inside is all that follows its quote, a `)` included, as
    Chromium reads it. Where the lexer can't match CSS Syntax 3 the
    text gives nothing more: a quoted `url(` it reads as a bad URL
    (`url("a"/*) … */)` is a function, a string and a comment to the
    standard), and an escape in an at-rule's name, a function's name
    or a property's name at a declaration's start (`@font\2d face`,
    `\2d -x`), names the lexer leaves as written. (Before: a `url(` the
    text ended inside gave nothing, where a browser loads it, and a bad
    URL's remnants were read on.)
  - **A declared pixel isn't fetched.** An `img` whose `width` and
    `height` attributes, those present and at least one, are each a
    plain number of 3 or less, and whose `style` attribute names neither
    `width` nor `height`, is not taken: the page drops it as tiny (38)
    whatever the cache holds, so fetching it would only tell its sender
    the mail arrived. This narrows the price of decision 1: an unlisted
    pixel that hides only by CSS is still fetched once at arrival. The
    guess can be wrong one way, an image the page would have shown,
    which costs a click.
  - It still disagrees with the browser, by misses only: what comes
    after a scan's end, an escaped `u\72l(`, a `<head>`'s `<noscript>`
    whose content a browser moves out. A miss waits for the control.
- **Logs:** a fixed line naming the account and counts, never a
  Message-ID, a URL or an error's words. Nothing in status.json, no SSE
  event when a pass ends.
- **The phone** (piece 2). Both `/img` routes gain `Phone: true`, and
  `/body` on the listener sends `gen`, `state`, `images` and `failed`.
  `Page.PartsOnly`, `data-images="parts"` and mailframe.js's `partsOnly`
  are deleted, not switched off: the phone's frame is built by the code
  the desk's is, `cspFor(origin, imgBase, partBase)`, its origin the
  page's `data-origin`, on the listener `Server.origin`'s
  `https://<name>:<port>`. So a phone frame's `img-src` is
  `https://<name>:<port>/img/<account>/<gen>/
  https://<name>:<port>/part/<account>/<msgid>/ data:`: never a scheme
  source, no host but the listener's own with its port, either prefix
  only when valid. **An attachment's frame with no valid part prefix
  gets no image base either** (D13), on the desk too: the viewer gives a
  frame its image base, its control and its ask only once
  `partBaseFor` has taken the prefix its link gave, so such a frame
  names `data:` alone, as the rule has it, by construction and not by a
  mode. The page asks as the desk's does: by itself for `legacy` and
  `evicted` (Jordan, decision 8: the phone as the desk) and, joining
  only, for `pending`; "Load N images" for the rest; an HTML or Markdown
  attachment's frame on a tap. `GET /img` there is what it is on the
  desk: one `Sec-Fetch-Dest: image` or a 403, and a whole 200 under
  `part-sandbox` only for the canonical path. Any other spelling is
  never a 200 and never a redirect that leaves: the handler's 404, the
  mux's 405 for a path that matches only `POST /img`'s pattern (an
  escaped slash in its last segment), or the phone writer's fixed 500
  for a path the mux would redirect to its clean spelling (a dot
  segment, `//`). The phone's `HEAD` and `none`-navigation rules are not
  widened for it.
  `POST /img` is a phone mutation like `/tag`: the listener's Origin,
  `same-origin`, the cookie. What the threat model gains: a message
  still can't make the browser ask the listener, or anything else on the
  machine's name, for a path of its choosing with the cookie attached,
  because a same-origin URL is dropped before the map pass and a mapped
  value is the base and a canonical decimal; the path source is the
  second wall, as wide as hostile 76 pins it per engine, and the routes
  under `/img/` and `/part/` are what stands behind it on the phone as
  on the desk. And the open signal the phone didn't give: mail that
  arrived under the proxy still gives none; old and evicted mail now
  tells its sender the open's time from the server's address, as on the
  desk, by decision 8.
- **Declined at the design review.** The occurrence test's own decoding
  (`occur.go`, Go's text decoding over the whole content) is left as
  4b built it: a URL that mixes `&amp;` with a bare `&times…` or
  another legacy name occurs in neither spelling and loads neither at
  arrival nor on a click. Changing what a POST may ask for is not this
  step's. A power cut can still lose an image's bytes behind a synced
  index (a mapped image that 404s until evicted); only the index and
  its directory are synced before the line.

**As built (piece 1: prefetch, server only).** `internal/prefetch` is
the queue and worker (`New`, `Kick`, `Run`), the pass, and the tokenizer
(`URLs`, scan.go); `prefetch.Mail` is implemented by `*web.Server`
(web/prefetch.go: `AccountReady`, `MailRevision`, `MailSince`,
`MailHeads`, `MailFrame`) and `prefetch.Store` by `*imgstore.Store`,
which gains `Prefetch`, `Start`, `Before`, `Seen`, `MarkSeen`, `Cursor`
and `SetCursor` (cursor.go, prefetch.go). `cmd/pneu` builds the
prefetcher beside the store, kicks every account at start and from
`OnSynced` as above, and joins it before the store closes. `/tag` and
its undo claim what they un-hold (`Server.claim`, beside `quiet`). The
phone, and the page's ask for `pending`, are piece 2. Where the design
was silent: `MarkSeen` takes a list, writes the claims it lacks in one
append and one sync, and answers those it wrote; the pass claims each
message it will read whole alone, and one whose claim was already there
(a write took it out of spam between the listing and the claim) is
someone else's and isn't read or fetched for. A write un-holds a group
when its changes take `-spam` or `-trash` and neither `+spam` nor
`+trash`; of `/tag`'s actions only an undo does, and it claims whether
or not the account has a start, which costs a line and fetches nothing.
The listing is `lastmod:<cursor>..`, open-ended and inclusive (notmuch
0.40 takes it), so a message at the cursor's own revision is listed again
and dropped as seen or old. A header read that fails ends the pass as a
failed listing does, before anything is claimed; so does a revision that
doesn't parse. An account with a start that isn't ready (a pull running
again) gets no pass until a kick finds it ready. No pass of any account
runs while a ready account whose ledger can be read has no start: the
worker's `starts` says so after a write it couldn't make (taking the
reread's word: a line the failed write left counts, and a ledger left
unreadable owes none), and then what was kicked stays queued and the
next kick tries the starts again, with no timer and no loop. A ledger
that becomes unreadable mid-pass (a failed ledger write, the pass's own
or a tag write's, whose reread can't read the file) stops the pass,
since every message would then read `pending`: the pass looks before
each claim, again between a message's whole read and its `Prefetch`
(an unreadable one there ends the pass and is no try), and before it
moves the cursor, so a pass that saw it so leaves the cursor; and
`MarkSeen` claims nothing from such a ledger. Step 1's comparison is
`imgstore.Before`, the one `State` makes. A failed step is tried again
after the whole list, and a panic in one is recovered as a failed try.
The cursor is the revision and a newline, validated (printable ASCII,
at most 256 bytes, the newline there) and not synced: a lost or torn
one sweeps, one torn short of its newline being none. A directory entry
a synced write depends on is synced in its parent: the roots `New`
makes (and each ancestor it made), a ledger file when an append makes
it, `.at` when made, and the account's cache directory, through the
cache root, before a line names a generation under it. Each such
parent is synced once a process as well, and again whenever it gains
one of those entries; a sync that fails is tried by the next write. A
cursor's rename isn't: the file under it isn't synced either.
`Prefetch`'s synced commit syncs the index, its directory, the
account's directory and so the cache root; it waits for the calls it
joined though its own start failed, then answers that failure; it also
stops at the caller's context (`ErrStopped`), and a storage failure is
`ErrStorage`. `MailHeads` skips an id no page could
name (CR, LF or NUL) and chunks its queries as the tag path does. The
pass logs only when it claimed, failed or was cut short. In the
tokenizer (as rebuilt on x/net/html and tdewolff's CSS lexer, 2026-12;
the hand-written scanner's own choices for comments, end tags,
references and CSS strings are the standard's now, above): a srcset's
first candidate is read as the standard reads one (leading whitespace
and commas skipped, trailing commas cut); an `img` whose decoded `src`
is remote says nothing of its `srcset`; a plain number for a pixel is
the page's `attrLength` language (digits, a fraction, `px`), a `width`
or `height` present and not plain makes it no pixel, and a style names
`width` or `height` when it holds either word, any case (`max-width`
counts); a `url()` holding an escape is not taken; an at-rule's prelude
ends at a `{`, `;` or `}` outside every bracket it opens (one left open
runs to the text's end, giving nothing); a custom property's
declaration ends at `;` or the `}` it didn't open, its brackets
counted; `<image>` is read as the `img` the parser makes it; a
`<template>`'s contents, nested ones counted, give nothing; the scan
ends where it declines (the markup and CSS bullets above).

**As built (piece 2: the phone).** Both `/img` routes carry `Phone:
true` (routes.go), and `/body` sends the image fields wherever the
server has a store (read.go), so the listener's `/body` is the desk's
byte for byte (`TestImgPhone`). `Page.PartsOnly`, `data-images="parts"`
and `partsOnly` in mailframe.js, app.js and viewer.js are deleted;
`cspFor(origin, imgBase, partBase)` and `imgBaseFor(raw, origin)` have
no mode. viewer.js's `frameScope(mi, href, origin, images, gen)` is the
one place an attachment's frame gets its part base, image base, map
and ask, each only when `partBaseFor` took the link's prefix (D13), and
node tests it on both origins with prefixes `partPrefix` takes and
`partBaseFor` refuses. mailframe.js exports `partBaseFor` on
`Pneu.mailImages` for it. app.js's `startImages` asks by itself with
`auto` for `pending` as for `legacy` and `evicted`; img.go is unchanged
but for comments, and `TestImgAutoPendingJoins` shows such an ask
answers at once with nothing in flight (no fetch) and `more` and then
the map while a `Prefetch` is fetching. On the listener `GET /img` is
an image load only: `HEAD` answers 405 (phoneHead admits pages,
versioned static files, parts and the Home Screen's routes; nothing of
ours HEADs an image), a `none` navigation 403, and a non-canonical path
404, but an escaped slash in the last segment, which matches `POST
/img`'s pattern and is 405 to a GET, and a path ServeMux would clean
(a dot segment, `//`), whose redirect the phone's writer refuses (500,
no class), as it does on any route there. The phone's remote-images
control is app.css's one rule beside the chip's. Where the design was
silent: the corpus's https server, which had stood in for both
`remote.test` and the phone's origin, now answers as a second name,
`phone.test`, the phone's origin (so a remote image is another origin
there and not dropped as the app's own), and serves `/img` there for a
phone case's generation; and because a frame resolves the map's relative
`/img` paths against the document that holds it (on the phone, the
listener's), a phone case with a generation renders into a document of
the harness's origin whose base is `phone.test`'s. run.sh counts each
generation's images on its own origin's server, and pins 76-phone's
admitted probes (now `76-phone-img-prefix`, both sources) to the same
per-engine lists as 76's, Chromium asking its mapped image twice as on
the desk. A case painted twice (`harness-phone-remote`,
`harness-remote-rerender`, `harness-key-forward`) passes each paint the
image base app.js would, read off that paint's own map with
`imgBaseOf` (none for the first), and its first paint's policy is held
to that base before the repaint; `sanitize-hook-identical` assembles
each case's shown document again from the arguments it was assembled
with (its origin, CIDs as filled, bases and options) and checks it is
the one shown; and both servers answer a `HEAD` of `/img` or `/part`
405 and record it, which fails the run, so no request for either goes
uncounted. No engine's skipped inventory changed.

**Review fixes (2026-12-14).** After the build's review (Codex), by its
findings' numbers: 1, a ledger that can't be read admits nothing (the
step's look before `Prefetch`, the cursor's, `MarkSeen`'s refusal); 2,
D6 says a shutdown after its last check may find a true line; 3, the
entries a synced write depends on are synced in their directories; 4,
no pass runs while a ready account with a readable ledger has no
start; 5, docs/agents/trackers.md states the failed claim's exception;
6, `Prefetch` waits for what it joined when its start fails; 7, a
numeric reference is at most seven digits and printable ASCII; 8, an
at-rule's prelude is read with its nesting; 9, a twice-painted case
gets the page's image base for each paint; 10, the hook comparison
assembles what each case showed; 11, a `HEAD` of `/img` or `/part`
fails the corpus; 12, D12 and decision 7 count one ask and up to five
more; 13, P3 and the phone's bullet say what a non-canonical path
answers, and what `/part` does; 14, a cursor ends in its newline; 15,
D6 defers to D7 on a failed append; 16, the cache is measured under the
generation's lock. And two the builder raised: the five named
references are decoded (D10 as rewritten above), and `<image>` is read
as an `img`.

## Order

1 before 2 and 3: the tables come from it. 2 and 3 are independent of each
other and of 4. Inside 4: 4a, then 4b and 4c together (the route is
useless without the frame), then 4d, which brings the phone.

New area file `docs/agents/trackers.md` and its AGENTS.md row with 4a;
AGENTS.md's Shape paragraph ("pneu itself talks to Google only…") gains
the fetcher with 4b, when the daemon first calls it.

## Where it stands (2026-12-14)

- **Built:** step 1 (`ae1bb0f`): trackeval, and mailframe.js returning
  `trackers`. Run on both real accounts; findings above. Step 2
  (`0ed9199`, review fixes `49e9203`): trackers.js with the entries
  above, names, the `blocked` chip. Step 4a (`994f0f1`, review fixes
  `8caab08` and `a5c47e6`): `internal/imgproxy`, the fetcher, with
  docs/agents/trackers.md and its AGENTS.md row. Nothing calls it yet.
  Step 3, shrunk (`0cf6bb0`, review fixes `d55c0d7`, `80b3e50` and
  `9f57c98`): `cleanLink`, `utm_*` and the three unwrap rules in
  trackers.js, the chip naming only services, and what step 2's second
  review was owed (a picture keeps the sources its visible image loads;
  `background` and a lone `<source>` count only where they would load;
  `app-blocked-sinks` asserts the scroll and app.js's own redraw). With
  it, the ten places mailframe.js and actions.js backtracked
  quadratically on a message's text are linear, and the corpus test
  reads what it serves, so Go's cache keys on it.
- **Left by step 3,** none of it a fetch:
  1. A hidden image and a visible one that name the same URL: the hidden
     one goes and is reported, and the visible one still loads the URL.
     Only a kept `<source>` of the same picture is taken out of the
     report (section 2, As built). Closing it means comparing every drop
     against every image that survives; the proxy changes what
     "blocked" means before that is worth building.
  2. A `<source>` after its picture's only image is still counted as
     one the image could load. Declined: an over-report on malformed
     markup, and ordering logic at the frame risks a wrong guess the
     other way.
  3. No phone variant of hostile 73; the phone runs the same
     mailframe.js and its pages are in the corpus for everything else.
  4. Closed with 4c. Four expressions in mailframe.js had been left on
     the builder's judgement alone; Codex read them at 4b's design
     review. `LEN_CSS` was quadratic and `ATTRIBUTION` cubic inside its
     400 characters, and both are now linear; `CSS_STRING` with
     `CSS_OPAQUE`, `substituteSans` and `FORWARD` were linear and stay.
- **Built, 4b and 4c** (design `299360d`; 4b `1f984a6`; 4c `4cae830`;
  review fixes `0900c4b` and `01205a1`): `internal/imgstore`, the two
  `/img` routes with `DestImage`, `/body`'s four fields, config's
  `images` block, the daemon's one fetcher and one store; the frame's one
  image policy with `remoteImages` gone, the page's ask, "Load N images"
  and repaint, the viewer's, and the corpus re-pinned with cases 75 to 79
  and the page checks. On the desk only, and with no account started:
  every message is `legacy` or `held`, so images load through the server
  at open, and the sender still learns the open's time until 4d. With
  4c, `LEN_CSS` and `ATTRIBUTION` are linear (item 4 above: the other
  three were read by Codex and are linear).
  What 4a was owed is paid: config sets the ceilings, AGENTS.md's Shape
  names the fetcher, the index's `used` is reserved before a batch and
  exact once a generation's fetches have returned, `/img` serves our type under `nosniff` to an
  image destination, and a `type` failure is in the index to be counted.
- **Left by 4b and 4c:**
  1. Neither engine matches a CSP path source segment by segment:
     Chromium decodes the path and compares by prefix, so `<gen>%2F0` or
     `..%2F..%2Fstatus` under a base passes the policy (WebKit lets fewer
     through). No URL of the kind can be in a frame: a same-origin URL
     is dropped before the map pass, and a mapped value is the base and
     a canonical decimal or it isn't used. `GET /img` serves only the
     canonical path; `/part` would serve a message whose Message-ID is
     this one's and a slash. Case 76 pins what each engine admits, on
     both origins, so a change shows. The frame's filter is the wall
     there, the CSP's path the second one, and narrower than it reads.
  2. A message's 60 URLs and 24 MiB are its generation's for as long as
     the index lives. Past them an image is answered `retry` and the
     control stays, and a click then loads nothing more until the
     generation is evicted. After a crash, or a commit that failed, a
     generation counts every fetch then in flight at its most, so it
     may load no more until evicted. Both err toward fetching less.
  3. A message of more than 100 unmapped images lists the first 100; the
     rest are listed after the repaint and wait for the control.
  4. A failed lookup on the POST logs the Message-ID, as every route
     that takes one does (declined at the second review: not a URL the
     fetcher was asked for).
  5. In WebKit the frame's ResizeObserver reports one loop when mapped
     images arrive (a muted "Script error."). The corpus allows it on
     case 38's page alone, counted; the sizing is unchanged.
  6. Under Chromium's virtual clock a thread-page wait that runs to its
     bound can eat the corpus's whole time budget, so a failing page
     check may end the run without results. Two checks were rewritten to
     wait on a state the page reaches; others that wait out a bound have
     the same weakness.
  7. `TestSilence` (internal/client) and `TestCleanTmpRespectsLieerLock`
     (internal/gmi) each failed once in a full `go test ./...` while
     other sessions' suites ran, and pass alone. Neither is this work's.
- **Built, 4d** (design `302fdc3`, after its review `e731498`; prefetch
  `f5575a2`; the phone `3051a80`; review fixes `2fd4fee`):
  `internal/prefetch` (the queue, the pass, the tokenizer), the store's
  `Prefetch`, the ledger's `seen` claims and the cursor, each account's
  start written by itself, the claim a write of ours makes when it takes
  mail out of spam or trash; both `/img` routes on the phone, `/body`'s
  image fields there, `partsOnly` deleted for the one policy on the
  page's own origin, an attachment's frame scoped by `partBaseFor`, the
  page's joining ask for `pending`, and the rules in AGENTS.md,
  docs/agents and docs/phone.md rewritten with it. The corpus: Chromium
  243 cases, WebKit 240, each engine's skipped inventory as it was.
  From here an account's new mail is prefetched and never loads by
  itself at open; what came before its start is `legacy` and loads at
  open as before.
- **Left by 4d:**
  1. A fetch's time is the sync's, and a sync can follow the reader
     opening the app. A sender can learn when a sync ran, never which
     message was opened (Settled for 4d, "What a fetch's time tells").
  2. Whatever a pass was working on when the daemon stopped, or failed
     on twice, stays claimed and `pending`: the control, a click. The
     same for a message whose time can't be read (more than eight
     copies) and for one held as spam when a pass first saw it.
  3. A tag changed outside pneu before a pass saw the message (Gmail's
     own page taking it out of spam) is taken as it is found. And a
     claim that couldn't be written when a write of ours un-held a
     message leaves it for a pass to take as newly arrived.
  4. The tokenizer misses what it can't read for certain: an
     `image-set()` string, a `<source>`, and everything after an
     `<svg>`, `<math>`, `<noscript>`, `<select>` or a `<script>` holding
     `<!--` (the last until x/net/html's escaped-script fix). Each is a
     control at open, never a wrong fetch. (A named reference beyond
     the five and a nested `template` were misses too until the
     tokenizer became x/net/html's, 2026-12.)
  5. `occur.go` decodes the whole content as text, so a URL that mixes
     `&amp;` with a bare `&times…` (or another legacy name) loads neither
     at arrival nor on a click. Changing what a POST may ask for wants
     its own review.
  6. A power cut can lose an image's bytes behind a synced index (a
     mapped image that 404s until evicted), and a replacement that dies
     between its rename and its new directory reads as `evicted`.
  7. The first pass on an account is a sweep: every message's headers,
     a hundred to a notmuch call, once. So is the pass after a lost
     cursor or a rebuilt database.
  8. On the phone a non-canonical `/img` path is the handler's 404, the
     mux's 405, or the phone writer's fixed 500 for a path the mux would
     redirect; never a 200 or a redirect that leaves. That 500 is the
     writer's on every phone route.
  9. The harness still has no guard for a wait that never comes true
     under Chromium's virtual clock (4b and 4c's item 6): the phone
     builder met it again, as a run with no results.
  10. `cmd/pneu`'s tests failed once in a full `go test ./...` while
      other sessions' suites ran and passed alone and on the next full
      run; the test's name wasn't captured. `internal/link/link_test.go`
      fails `gofmt -l`, from before this work.
- **Next:** no step of the design is owed. First the owner's check on
  real mail: a message that arrives after the start opens with its
  images there and no `POST /img` that starts anything (the page's one
  `auto` ask for a `pending` message is answered at once); the account's
  ledger gains a `seen` line and a generation line for it. Then, after
  a week or so of mail, a follow-up session, from evidence as step 1
  was:
  1. Measure without printing content: per account, from the ledger and
     the cache's indexes, how many messages a pass claimed, how many got
     a generation line, and how many of those have nothing mapped or
     recorded failures, by category; and with trackeval or a twin (its
     rules: counts, hosts, parameter names), the URLs the page lists as
     `unmapped` that the tokenizer didn't emit, by the shape of the miss
     (item 4 above). The table goes to the owner before anything is
     built.
  2. Independently, the harness guard (item 9): a page check's wait
     that runs to its bound under Chromium's virtual clock fails that
     check by name.
  3. From 1's table, what to fix in the tokenizer, and `occur.go`'s
     decoding (item 5) only if a mixed-escape URL occurs in real mail:
     that one changes what a POST may ask for, so it is designed here
     first and gets its own review.
- **Method:** one fresh Opus agent per piece, in its own git worktree
  (another session lands on main meanwhile), from a brief naming this
  file and the files it touches; one Codex pass after each build, a
  second only where the first finds something at the mail frame, the
  policy classes or the fetcher. 4a took both passes and two fix rounds,
  each a fresh agent from a brief naming the review file. Codex's
  sandbox can neither write `/tmp` nor open a loopback socket, so it
  reviews Go by reading and the test runs are ours. A package that
  talks to a host mail chose owns its connection from the first brief
  (dial and handshake itself, one connection to a transport made for the
  request, no read before the first write, the socket closed by us):
  both of 4a's serious findings were Go's transport draining a closed
  body and logging bytes sent before a request. Run the corpus as
  `go test -count=1 ./testdata/hostile`: a cached pass was once
  reported right after mailframe.js changed. The test now reads every
  tree run.sh serves, so the cache keys on them, and `-count=1` stays
  the habit. Step 3 took both passes, a fix round and a second, narrower
  one. What its reviews taught: a regex over a message's text is read
  for backtracking before it is written (`X+$` not anchored at the
  start, two optional runs over the same characters), and a replacement
  is tested against the old expression inline, on a table and on random
  strings; under Chromium's virtual clock a timer can't see slow script,
  so a linearity check counts work (`picture-linear` counts URL
  constructions); and the harness maps only the literal
  `https://remote.test/`, so a case that respells that origin is
  testing the harness. 4b and 4c went as two agents, the server first
  and the frame from its report, on one branch landed together; a
  design pass, one after the build, a fix round, a second pass that
  cleared the frame and the Checker and found the store still short,
  and a second fix round read by the coordinator. What they taught:
  Codex's service refused the first after-build prompt as a security
  risk a minute in, and nothing reported it, so word a review as
  conformance to the written design (what the code must guarantee, not
  how to break it), run the companion directly and watch its own exit;
  a store that publishes from memory needs its every answer traced to a
  committed index; and the server's prefix is taken from its own map
  values, never rebuilt by the page (Go's `url.PathEscape` is not
  `encodeURIComponent`). 4d went as a design written by the
  coordinator, a design pass, two agents on one branch (prefetch, then
  the phone from its report), one pass after the build, and one fix
  round read by the coordinator; no second pass, since the first found
  nothing at the frame, the policy classes, the listener's admission or
  the fetcher. What it taught: the design pass paid most (fifteen
  findings before a line of code, among them that `lastmod` says what
  changed, not what arrived, so "not in the ledger" would have fetched
  at the reader's touch); number the review's findings into the design
  and brief each as "build it as written, with a test that fails
  without it"; ask a builder for its report under a word count, because
  a long one arrives cut off and the tail is where "not built as
  written" lives; ask the after-build pass whether any case now passes
  because of the harness (three did not hold what they said); and have
  a fix agent break each harness fix on purpose, which caught one of
  its own checks comparing a value against itself.

## Decided (Jordan, 2026-12-13)

1. **Prefetch at arrival** (4d). The open tells nothing; the price, taken
   knowingly, is that the server fetches for mail nobody has read and an
   unlisted pixel reports "opened" once at delivery.
2. **Old and evicted mail loads on open,** through the proxy (4c).
3. **An agent may run trackeval on real mail** and read its output, which
   stays hosts, counts and parameter names.
4. **Link cleaning is built, shrunk** (step 3): `utm_*` stripped and the
   three unwrap rules the evidence holds, with the fixes owed from
   step 2's second review.
5. **The chip names only services.** Its line is the named services,
   up to three and then a count of the rest; the other hidden images
   stay in its hover list; a message with only unnamed ones has no chip.
   Built with step 3.

Decided 2026-12-14, before 4d:

6. **An account's proxy starts by itself,** the first time the daemon
   runs a build with prefetch, and for an account added later the first
   time it is ready. No command and no key to turn it off.
7. **A page that opens a `pending` message joins its pass:** it asks
   with `auto`, which starts no fetch for `pending`, and paints again
   when the arrival's own fetches return (one ask and up to five more
   per batch while an answer says `more`). Nothing else is drawn.
8. **The phone behaves as the desk:** old and evicted mail loads at
   open there too, through the server, which tells its sender the
   open's time; the phone gave no such signal before.
