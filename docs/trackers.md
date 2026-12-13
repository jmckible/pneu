# Trackers: pixels, links and the image proxy

Design, 2026-12-13. Not built, and not yet reviewed: each piece below gets
its Codex design pass before code, as docs/actions.md did.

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
- **One table, one file: `web/static/trackers.json`.** Receipt hosts with
  names, path rules, parameters, unwrap rules, redirectors; sources and
  fetch dates inside it. mailframe.js and actions.js read it (it joins the
  lazy load at `loadMailFrame`), the prefetcher reads the same bytes
  through the embed, node tests `require` it. `RECEIPT_HOSTS` and
  `REDIRECTORS` move into it, HubSpot's numbered families written out.
- **A rule is added from evidence in the user's own mail** (`trackeval`,
  below), not from upstream lists: two of the three we drew on stopped
  changing in 2021 and 2022.
- **Opaque redirects are never resolved.** Following one is the click, and
  a GET can spend a magic link, confirm a subscription or unsubscribe. They
  stay labelled `(redirect)`.
- **After the proxy there is one image policy, on the desk and the phone:**
  `img-src <origin>/img/<account>/<msgid>/ <origin>/part/<account>/<msgid>/ data:`.
  No scheme source anywhere, `remoteImages` and its `https:` are deleted,
  and a remote URL the proxy doesn't hold fails closed under CSP.
- **Opening a message never causes a fetch to a host the mail chose.**
  `GET /img` serves the cache or 404. The server fetches only at arrival
  (prefetch) or on a POST the page sends when the reader asks.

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
`kept`, remote image URLs left in the assembled document from img src and
srcset, poster, background and CSS `url()`); `linkHosts` (per host of a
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
it; everything else is counted as `(other)`. Bodies are assembled with
remote images on and then only parsed (DOMParser), never put in a frame.
Shared with ctaeval and under its contract (docs/actions.md, "Evaluating
it"): the extractor (internal/testmail/cmd/ctaeval, built as
`trackeval`), the wrapper's temp dir and process supervision
(scripts/evalrun.bash), and the local server and Chromium over the
DevTools pipe with all network blocked (scripts/evalbrowser.mjs). Code:
scripts/trackeval, scripts/trackeval.mjs; tests in trackeval.test.mjs
and internal/testmail/cmd/ctaeval/trackeval_test.go, on the fixture and
invented bodies only. `TRACKEVAL_CONFIG` overrides the config path.

## 2. Say who tracked

`postProcess` records what it removes instead of only removing it:

```js
// ctx.trackers: [{ name: 'Mailtrack' | null, host: 'mltrk.io', why: 'host' | 'path' | 'shape' }]
// assemble() returns it deduped by host, capped at 8, with the overflow count.
```

- `name` comes from trackers.json only. A shape-only drop has no name and
  shows its host, drawn the way the `o` chip draws a destination (capped,
  controls visible); there is no public-suffix list, so it is the full
  hostname.
- The chip sits with the `o` chip in the message header: `tracked ·
  Mailtrack`, or `tracked · 3` with the list on focus. Thread pane only: a
  list row would need the server to judge HTML.
- Path rules join the host rules in `imageURL`, for bulk senders whose
  pixel shares a host with their logos. Each is `{host, path, name}`, the
  path a prefix or a fixed pattern, taken from what trackeval shows. They
  mostly name what the shape rule already drops.
- Held mail (spam, trash) reports the same way: the chip says what the
  message carries, whether or not images were asked for.

## 3. Links

One pure function beside `appLink`, tested under `node --test`:

```js
// cleanLink(raw, table) → { url, stripped: ['utm_source', …], unwrapped: 'safelinks' | null }
// url === raw, byte for byte, when nothing applies.
```

- **Strip by text, not by `URLSearchParams`.** Split the query on `&`, drop
  the pairs whose name is listed, join the rest untouched. Re-serialising
  re-encodes the parameters that stay (`%20` to `+`), which breaks signed
  URLs.
- **Two lists.** Analytics for the destination site (`utm_*`, `fbclid`,
  `gclid`, `msclkid`, `igshid`): stripped everywhere. Recipient identifiers
  (`mc_eid`, `_hsenc`, `mkt_tok`, `vero_id`): stripped except on their own
  vendor's hosts, where they are how a preferences or unsubscribe page
  knows who is asking. Each entry is `{param, keepOn: [hosts]}`.
- **Unwrap only when the destination is in the URL**: `{host, path, param}`
  entries (Google's `/url?q=`, Outlook Safe Links' `?url=`, and whatever
  trackeval finds). At most twice. The result goes back through `LINK_OK`
  and `appLink`, or a wrapper is a way to link into the app; a result that
  fails leaves the original link as it was. This gives the sender nothing:
  they could have written the destination themselves.
- **Where it runs:** the link loop in `postProcess`, after the existing
  checks, and on the declared action's URL in actions.js. The frame's DOM
  is what the heuristic, the hints and the open-time recheck read, so they
  agree by construction; the JSON-LD URL is captured before sanitizing and
  needs the same call, or the chip and the body link disagree.
- **Not plain-text bodies.** `textbody.go` linkifies in Go, so cleaning
  there is a second implementation of the table's semantics, and a
  text/plain URL is at least shown in full. Revisit if trackeval says it
  matters.
- A link the cleaning broke: Open in Gmail has the original.

## 4. The image proxy

Replaces PLAN.md's Later entry. Four parts, in dependency order.

### 4a. The fetcher (`internal/imgproxy`)

The third thing that makes pneu talk to a host it didn't choose, after
lieer and one-click unsubscribe; modelled on `internal/unsub/oneclick.go`
(resolve once, vet every address, dial the pinned one) and
`internal/webpush/dial.go` (`controlPublic` at the socket).

- https, port 443, IPv4, every resolved address public; no proxy from the
  environment, no cookies, no Referer, no Accept-Language, one constant
  User-Agent.
- Redirects by hand, three at most, each hop vetted the same way. This is
  what closes the two gaps mailframe.js admits to: a public name that
  resolves to the LAN, and an accepted host that bounces to a tracker.
- A 200 whose bytes sniff (`http.DetectContentType`) as PNG, JPEG, GIF or
  WebP and whose header agrees. Never SVG. Bytes are stored and served as
  they came; nothing is re-encoded.
- Caps: 8 MiB an image, 60 images and 24 MiB a message, four fetches at
  once, two a host, one deadline over DNS to body.
- A URL and a host are mail content: never logged. Failures are categories
  (`refused-address`, `type`, `size`, `timeout`…), as unsub's are.

### 4b. The cache and the routes

`$XDG_CACHE_HOME/pneu/img/<account>/<sha256(msgid)>/`: `index.json` (URL →
n, type, size, or a failure category so a dead URL isn't retried on every
open) and the files `n`. Per message, no sharing between messages: the
route and the CSP are per message like `/part`, and a newsletter's logo
stored twice is cheaper than a ledger of who may read what. A size budget
(config, 1 GiB) evicts whole messages, oldest first.

```go
{Method: "GET",  Pattern: "/img/{account}/{msgid}/{n}", Phone: true, Types: imgTypes /* part-sandbox, the four raster types */, Dest: DestImage, Cache: CacheNoStore, Handler: handler((*Server).img)},
{Method: "POST", Pattern: "/img/{account}/{msgid}",     Phone: true, Types: jsonTypes, Cache: CacheNoStore, Wait: time.Minute, Handler: handler((*Server).imgLoad)},
```

- `GET` never fetches. `DestImage` is new: only `Sec-Fetch-Dest: image`,
  so a proxied file is never a document.
- `POST` takes the URLs the page found (at most 100), fetches the ones the
  index lacks, and answers the new map. It is the only way an open leads
  to a fetch, and it is the page's, with the usual Host and Origin checks.
- `/body` grows the map, the way it carries `cids`:

```json
{"html": "…", "cids": {…}, "hold": false,
 "images": {"https://cdn.example/logo.png": "/img/work/%3Cid%3E/0"}, "scanned": true}
```

### 4c. The frame

- `imageURL` maps a remote URL through `images` exactly as it maps `cid:`
  through `cids`; the mapped paths join `ctx.parts`, so a message that
  writes an `/img/` path itself is dropped as any same-origin URL is.
  `srcset` candidates and CSS `url()` map the same way (`rewriteCssCids` is
  the pattern); what isn't mapped stays remote and CSP refuses it.
- Unmapped remote images are counted, as `remote` is today, and the
  existing click-to-load control becomes "load N images": it POSTs the
  URLs and re-renders into the same frame. Spam and trash start there
  (`hold`), as now.
- A message never scanned (`scanned: false`: older than the proxy, or
  evicted) and not held loads on open, by the same POST. That is today's
  behaviour for old mail, through the server. A scanned message's unmapped
  images wait for the click, so a URL hidden from the scanner can't be
  turned into an open signal.
- HTML and Markdown attachments (viewer.js) use the same POST against
  their message, never prefetch.
- Hostile corpus: `remoteImages` goes from the harness; the cases rendered
  with it (35, 38–41, 67) are re-pinned against the one policy; run.sh's
  invariant becomes "no request to any host but the app's", in both
  engines. Case 67's redirect moves to the fetcher's Go tests; `Auth`'s
  rule stays.

4a to 4c ship without 4d: every image then loads through the server at
open. Sender still learns the open's time, nothing else; the phone gets
remote images.

### 4d. Prefetch at arrival

- After each sync (`gmi.Options.OnSynced`), per account: inbox, not spam,
  dated within two days, with no cache directory yet. The directory is the
  ledger; a first pull's ten years are never prefetched.
- The server finds URLs without parsing HTML (there is no parser in the
  stdlib and no sanitizer on the server, by rule): `https` URLs in
  `src=`, `srcset=`, `background=`, `poster=` and `url(…)`, entity-decoded.
  Never `href`. It will disagree with the browser; that is priced in
  above. An extra URL is one cookieless GET within the caps, which every
  mail client's image loading already offers a sender.
- It skips trackers.json's receipt hosts and path rules, so a read-receipt
  tool sees no open at all. An unlisted pixel is fetched once at arrival
  and never again: the sender learns the mail was delivered to a client
  that prefetches (Apple's Mail Privacy Protection gives the same answer),
  not whether or when it was read.
- A key the browser can't match (the two URL serialisers differ on odd
  input) is a miss, healed by the click, which stores the page's spelling.

## Order

1 before 2 and 3: the tables come from it. 2 and 3 are independent of each
other and of 4. Inside 4: 4a, then 4b and 4c together (the route is
useless without the frame), then 4d. docs/phone.md's "No remote images on
the phone" ends at 4c.

New area file `docs/agents/trackers.md` and its AGENTS.md row with 4a;
AGENTS.md's Shape paragraph ("pneu itself talks to Google only…") gains
the fetcher then too.

## Decided (Jordan, 2026-12-13)

1. **Prefetch at arrival** (4d). The open tells nothing; the price, taken
   knowingly, is that the server fetches for mail nobody has read and an
   unlisted pixel reports "opened" once at delivery.
2. **Old and evicted mail loads on open,** through the proxy (4c).
3. **An agent may run trackeval on real mail** and read its output, which
   stays hosts, counts and parameter names.
