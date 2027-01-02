# Plan

## Shape

- **Gmail stays the backend.** Server-side filters, spam handling, and the phone app
  all keep working untouched. pneu is a view, not a migration.
- **Substrate:** [lieer](https://github.com/gauteh/lieer) syncs each account (Gmail
  API, two-way tag↔label) into a maildir; **one notmuch database per account**.
  notmuch is the entire data layer — the app has no database of its own. Two
  databases rather than one because notmuch keys tags by Message-ID: a message
  present in both accounts (mail between them, a CC to both) would share one tag
  set, and each account's pull rewrites tags to its own labels — a reply from the
  work address to the personal one lands back in the work inbox on the next push. The unified
  view is two queries merged by date; a cross-account thread shows twice, as it
  does on the phone.
- **Frontend:** a Go server bound to 127.0.0.1, opened as `http://pneu.localhost:PORT`
  in an `--app` window of the default browser via Omarchy's
  `omarchy-launch-or-focus-webapp`, which takes any Chromium-family default and
  falls back to chromium (Chromium resolves `*.localhost` to loopback without
  a hosts entry). Chromium is the HTML engine; that is the whole reason this is a
  web app — and the default browser's main process is already resident, so the
  window costs nearly nothing. A Qt or WebKitGTK reader would load a second
  browser engine (and a Qt one would join the `qt-app` scaling table; a chromium
  `--app` window inherits `browser-scale-sync` for free).
- **The Omarchy integration lives here; a user's layout doesn't.** The unit,
  desktop entry, theme-set hook, `pneu open`, and the bar widget (an Omarchy
  shell plugin, `manifest.json` at the repo root so `omarchy plugin add` can
  clone it) ship in this repo. Where the window sits — a scratchpad, a
  keybinding, window rules — is the user's dotfiles (the author's included),
  and the widget's click command is a setting so it can summon that layout.
  Sync is *not* glue; the server owns it (below).

## What matters

1. **Unified inbox.** `tag:inbox` across both databases, merged by date. It is the
   default and only primary view — like the phone's All Inboxes.
2. **Safe HTML.** Sanitize in the browser with vendored DOMPurify (`WHOLE_DOCUMENT`,
   so head `<style>` survives — marketing mail depends on it), then inject into an
   `iframe srcdoc` with `sandbox="allow-same-origin allow-popups
   allow-popups-to-escape-sandbox"` — same-origin so the parent can measure and
   auto-size the frame, popups so links open in a browser tab; **never**
   `allow-scripts`. A CSP `<meta>` as the first element of the frame's head:
   `default-src 'none'; img-src http://pneu.localhost:PORT data:; style-src
   'unsafe-inline'; font-src data:`. A srcdoc frame also inherits the app
   page's CSP, so the app page sets only `script-src 'self'; object-src 'none';
   base-uri 'none'` — nothing the frame's own policy has to grant. The sandbox
   is the script wall, DOMPurify is
   depth (it strips `<meta refresh>`, forms, `<base>`), CSP is what actually
   enforces remote-image blocking including CSS `url()`. Remote images load by
   default (`img-src` gains `https:`, never `http:`), minus receipt pixels: every
   URL on a read-receipt tool's host (Mailtrack, Superhuman, Yesware, HubSpot
   Sales…; never a bulk sender's host, which also serves the logos), and every
   remote `<img>` 3px or smaller or hidden by inline style. Spam and trash keep
   click-to-load — an open there confirms the address — which re-renders the
   srcdoc with the relaxed `img-src`, since a policy can't loosen in place. Links
   are rewritten to `target=_blank` after sanitizing (DOMPurify strips `target`).
   The frame gets a white background regardless of theme. `cid:` images served
   from a message-part endpoint.
3. **Triage as keystrokes.** Gmail bindings: `j`/`k` move, `a` archive (`-inbox`),
   `#` trash (`+trash -inbox` — lieer allows only one of inbox/spam/trash), `s` star
   (±flagged), `U` mark unread, `z` undo, `/` search. Opening a thread removes
   `unread`. Archive and trash act on the whole thread; star acts on the newest
   message, unstar clears every flagged message the view rendered. Every action sends
   the explicit message-id list the view rendered, never `thread:X` — a reply that
   landed after render must not be swept up, and notmuch thread ids change on
   merge. Undo is the inverse tag op. The tag change lands in notmuch immediately;
   a debounced push (a few seconds; `gmi sync`, see AGENTS.md) follows so the
   phone agrees.
4. **Threads.** notmuch threads natively; conversation view, newest context first.
5. **Starred view.** The long-term shelf (bookings months out), one keystroke away.
6. **Search.** notmuch query syntax passed straight through. It's the engine, not
   a feature to build.
7. **Reply and compose, plain text.** `notmuch reply --format=json` builds From,
   In-Reply-To/References, recipients and the quote — with both addresses in
   `user.primary_email`/`user.other_email` it fills the recipients, but From is
   set by the server from the account whose database the thread came from —
   notmuch prefers whichever user address it finds in the original's headers,
   which is the wrong one for a message the other account sent. Mail shown as HTML
   is quoted from the sanitized DOM in the browser (the server has no HTML
   library), so the quote is what was read: a sender's text part can be markdown
   or a list of link targets, and is the quote only when the HTML can't be had.
   A reply that quotes goes out as multipart/alternative: the typed text, plus
   an HTML twin generated from it with the quote in Gmail's `gmail_quote` markup,
   since Gmail folds plain-text quotes only when it can match them to the
   original's text, which it often can't. A quoted link is `word <url>` in the
   text and a link on the word in the twin. Quoting the original's own HTML, as
   Gmail does, was weighed and declined: hidden HTML can diverge from the edited
   text (a trimmed quote could still go out), it needs a sanitizer on the way
   out, it forwards trackers to new recipients, and it complicates draft,
   re-render and send-hash state. A fold that breaks is fixed as that one text
   degradation.
   The draft lives in localStorage so parking the scratchpad loses nothing.
   Address autocomplete from `notmuch address`, scoped to recipients of sent mail
   and cached. Send via `gmi send -t` in that account's directory; pull right
   after so the sent message appears in the thread.
8. **Attachments.** List, download, open — served from the same part endpoint.
   An in-app viewer (SPEC.md, Thread page) shows images, PDFs, media, text,
   CSV, Markdown, HTML, invites and zip listings; the server picks the kind,
   so the part endpoint and the viewer agree on what a part is.
9. **Open in Gmail.** One key per thread. lieer filenames carry the Gmail message
   id, which deep-links. This is the escape hatch that makes every exclusion below
   safe: RSVP, labels, rich compose.
10. **Bar presence.** An Omarchy bar widget shipped as a shell plugin from this
    repo. Every notmuch change goes through the server (a sync or a tag write), so
    the server rewrites `~/.local/state/pneu/status.json` after each one — unread
    threads summed across the databases, recent senders, and each account's sync
    health — and the widget watches the file instead of polling. Sync health is
    the point as much as the count: an expired token otherwise kills sync
    silently, and the chip warns instead of showing a stale number.
11. **Theme.** CSS variables generated from the Omarchy theme's `colors.toml` by
    a theme-set hook shipped here; re-rendered on every theme-set. Mail bodies take the theme unless they declare their own colors.
12. **Sync.** A ticker goroutine in the server runs `gmi sync` per account every
    30 seconds, plus the debounced push after actions, and a sync when the
    window opens or regains focus, or when Gmail's push says the account
    changed (optional, docs/push.md). One process owns every
    write, so locking is an in-process mutex per account and SSE fires when a
    sync lands. Nothing else runs `gmi` unattended.

## What deliberately doesn't

- **Label management** beyond the four states (inbox / starred / trash / archive).
  Gmail filters keep doing any sorting server-side. Sorting by attention is
  pneu's own and never a label (Attention and the phone, below).
- **Rich-text composition.** Plain text with quoting.
- **Forwarding a message's own HTML.** A forward carries the text of what was
  shown, and its files (SPEC.md, "Forward"); the HTML stays home for the
  reasons a quote's does (7). Open in Gmail where the layout matters.
  (Forward and attachments on send were whole entries here: built, inline
  images with them: docs/compose-files.md.)
- **Snooze, send-later, undo-send, templates, signatures.** (Contacts left
  this list: read-only from Google, docs/contacts.md.)
- **Calendar RSVP.** Open in Gmail.
- **Spam handling.** Gmail's job, server-side. `tag:spam` and `tag:trash` are in
  `search.exclude_tags` of both databases. Phishing that reaches the inbox gets
  trashed, not reported.
- **Push as the default.** Polling, plus a sync on open and focus, is the
  baseline. Gmail's push needs a second GCP project, a Pub/Sub topic per
  mailbox and a consent per mailbox, so it's an opt-in: built as Instant
  mail (docs/push.md, INSTALL.md), which has the server's pneu talk to
  Google itself, three fixed API hosts, only to learn when to sync. It
  adds syncs; the poll stays as it is.
- **Multi-user.** One person, one machine at a time.
- **Emptying trash.** Gmail's 30-day auto-expunge.

## Decisions

- **Go, stdlib-first.** `net/http`, `html/template`, `os/exec`, SSE by hand.
  Chosen because the server is 1–2k lines of plumbing that runs 24/7 as a user
  service on two machines: a single static binary, ~15MB resident, deploys by
  copy — no runtime, no bundler. The Ruby-shaped parts of the problem (models,
  DB, forms) don't exist here, and the UI half is HTML/CSS/JS regardless.
- **notmuch via CLI `--format=json`**, not C bindings. Stable interface,
  trivially debuggable — and `notmuch show --include-html` is the MIME parser,
  not just the index: GMime underneath decodes charsets and hands back the part
  tree with content-ids; `--format=raw --part=N` extracts attachments (verified
  transfer-decoded; text parts come from the JSON's inline UTF-8 instead, since
  raw keeps the original charset). The server
  ships no MIME library and no HTML-security library (DOMPurify runs in the
  browser).
- **Two databases, selected per call** with `NOTMUCH_CONFIG`. Account identity is
  which database answered. A `flock` wrapper still guards manual `gmi` runs
  against the server's own.
- **localhost is not a security boundary.** The default browser is also the daily one, so every
  open tab can reach the port; DNS rebinding can read bodies. Mutations are POST;
  every request checks exact `Host` and `Origin`; a per-install token in a
  `SameSite=Strict` cookie, set on the `--app` window's first load. Roughly thirty
  lines, and it ships in step 2, not later.
- **No frontend framework.** Server-rendered HTML plus a few hundred lines of
  vanilla vendored JS: keybindings, DOMPurify, click-to-load images, an SSE
  listener that refreshes the view when a sync lands.
- **Send via `gmi send`** (Gmail API), reading the RFC822 message from stdin, run
  in the originating account's directory so From/credentials match.

## Gotchas already known

- **OAuth token lifetime.** The Gmail scopes lieer needs are restricted. An
  External consent screen left in *Testing* expires refresh tokens after seven
  days and sync dies silently every week: for the personal account set the app
  *In production* and click through the unverified warning (allowed under the user
  cap). For a Workspace account mark the OAuth app **Internal** on a GCP
  project owned by that org — skips verification and the expiry. One client per
  account; Internal can't serve the gmail.com account. lieer ships shared
  credentials, so self-made clients are a choice, not a requirement.
- Initial `gmi pull` on a large archive takes hours and real disk, on each
  machine. The server never runs it under the sync timeout — learned the
  hard way: its two-minute sync tried the full pull under a ten-minute
  timeout, was killed every cycle, and held the flock against the manual
  pull the whole time. It now runs the first pull as its own operation: no
  timeout, a stall watchdog, interrupted on shutdown (docs/onboarding.md).
- **Xapian allows one writer per database.** The Arch notmuch is built with
  `retry_lock`, so a contended `notmuch tag` blocks until the writer releases;
  the server bounds that wait with a deadline (and retries on builds that fail
  fast). During the initial pull, triage on that account stalls to the deadline.
- **notmuch config per database:** `new.tags` empty (the default `unread;inbox`
  would mis-tag anything a stray `notmuch new` picks up), `new.ignore` for lieer's
  state files, `search.exclude_tags=spam;trash`, both addresses in `user.*`.
- **Part numbering is depth-first per message** and nests inside
  `message/rfc822`; build the cid→part map from the JSON tree. Verify that
  `--format=raw --part=N` returns transfer-decoded bytes.
- **Push ignores conflicting changes** without `-f`, and the next pull overwrites
  them. A keystroke and a phone action inside one sync window can revert; the
  view re-renders from notmuch after every sync so it never lies about it.
- Verify `gmi send` carries the Gmail threadId from `In-Reply-To`, or replies
  split into new threads on the phone.
- Chromium `--app` derives the window class from host and path, dropping the
  port and the query string. Measured: the launch URL `/open?nonce=N` gives
  `chrome-pneu.localhost__open-Default`, which is what `pneu open`'s focus
  pattern and any user scratchpad match; a nonce in the path would change the class on every launch. The
  collision to avoid is another `--app` window on the same host and path.
- Extensions share the profile: umber's content scripts can match `about:srcdoc`
  frames. Hence the fixed white frame background.
- Sanitizer round-trip: DOMPurify serializes and srcdoc reparses, which is exactly
  where mutation-XSS lives. It doesn't matter because the sandbox has no
  `allow-scripts` — but that is the wall, so never add it. Verify the assembly
  against a hostile corpus before trusting it.
- Each machine is its own Gmail client: own maildirs, databases, tokens, server,
  full pull. Never share the maildir or notmuch directories over the NAS,
  Syncthing, or dotfiles — lieer's state and Xapian both assume one local writer.
- Gmail's threading and notmuch's (References-header) threading can disagree at
  the margins. Accept notmuch's; don't chase parity.

## Later

- **First-run onboarding in the app.** Built 2026-09-25; design, decisions
  and what was decided while building in docs/onboarding.md. `pneu account add` / `pneu account auth` replace the
  hand-written account setup in INSTALL.md; the server runs the first pull
  itself, as a child, automatically, with the account read-only until it
  lands. No staged pull: lieer already fetches newest first and saves as it
  goes, so the inbox is usable minutes in, and progress (phase, exact total
  after listing, "complete back to <date>") comes from lieer's own output —
  the resume file only records that a pull is unfinished.
- **Undo for a send.** Ruled worth building (2027-01-01), not designed:
  the look is chosen, the holding isn't. Send answers at once with a
  toast whose ring runs down over 8s and folds to the ring alone, as an
  action's does (docs/phone-native.md, "The toast folds"); Undo, or `z`,
  brings the draft back as it was; when the time is up it goes, with the
  arrow and tick `Sent` has now. A send today is handed to lieer at once
  and never repeated, so the design has to settle: where a held message
  waits (the server, on disk, since a window closes and a phone sleeps),
  and what a restart, a stop or a dropped client link does to one; that
  Undo and the send can't both win, with a late Undo told so; how a held
  send sits in the send log beside reserved, sent and unknown, what
  `/send/settle` and the duplicate check answer for it, and that its
  draft and outbox files last until it goes; what the thread, the draft
  and a second window show meanwhile, on the desk, the phone and a
  client; and how a send that fails after the page has moved on is said
  and its draft found again.
- **Trackers.** Naming blocked pixels, cleaning links and the image proxy
  below are designed together in docs/trackers.md (2026-12-13), whose
  "Where it stands" says what is built.
- **Image proxy.** docs/trackers.md, step 4, is the design and says what
  is built: all of it (2026-12-14), the fetcher, the image cache and its
  routes, the frame's one policy, which names no remote host, and
  prefetch at arrival, on the desk and the phone. At sync time the server
  fetches every remote image in new mail and serves it from the app
  origin, as Apple Mail Privacy Protection does: every open looks like the
  same prefetch, so open tracking stops meaning anything, and image hosts
  see the server once instead of the browser on every open. The server
  resolves each host itself and refuses loopback and LAN addresses, which
  closes the DNS-rebinding gap the browser-side URL filter can't
  (mailframe.js), and `img-src` narrows back to the app origin.
- **Contacts.** Sender photos on the phone and saved contacts in the
  address suggestions, read from Google Contacts: designed 2026-12-17 in
  docs/contacts.md and built, pending the owner's trial on the iPhone
  (its step 6). Google Contacts is pneu's address book, read-only;
  `pneu account contacts <name>` turns it on (INSTALL.md, Sender photos).
- **Mailbox switcher.** Investigate. The merged stream (SPEC.md, Index views)
  suits the author, but other users may want their accounts kept apart —
  work and personal especially, where one list mixes contexts and a
  work-hours glance shouldn't surface personal mail. A switcher with "All"
  as one option, not a replacement for it. Open questions: whether the
  choice persists, whether the bar count and SSE refresh follow it, what
  `c` defaults to, and how an account marker returns to rows under "All".

## Attention and the phone

Decided 2026-12-11. Steps 1 and 2 are designed in docs/attention.md,
steps 3 and 4 in docs/phone.md. pneu stops being only a reader: it
decides which mail interrupts, and it reaches the phone so Gmail's
notifications can go off. Each step of the order at the end gets its own
design doc and an adversarial review before code, as docs/actions.md and
docs/client.md did.

### The line

- **Gmail owns mail state; pneu owns attention.** Inbox, star, trash and
  archive stay labels, two-way. What a message is and whether it interrupts
  is pneu's, held in pneu's own state and never in Gmail or notmuch:
  removing pneu leaves both exactly as they were, and the phone needs no
  labels because the phone is pneu (below). Gmail filters still run first;
  mail a filter keeps out of the inbox never gets a verdict.
- **A verdict places and buzzes, nothing else.** It never archives, trashes,
  unsubscribes or marks read, and `tag:inbox` is untouched, so Gmail's inbox
  still holds everything. Clearing out the low buckets is a sweep the user
  runs (one key, undoable), never automatic.

### The verdict

- Two closed enums per message. Kind: `person`, `transactional`,
  `notification`, `bulk`, `noise`. Attention: `now`, `today`, `later`,
  `never`. Work versus personal is the account, not a kind.
- **A state file per account, not tags.** Tags were the first design and
  the design review (Codex, 2026-12-11) turned it down: a tag lieer ignores
  still bumps lastmod, so every verdict costs a Gmail metadata read at the
  next push and can sit in a refusal that replays the user's real changes; a
  same-named Gmail label is removed remotely or read back as a verdict; and
  an ignore list edited later turns every verdict into a label. So verdicts
  live under `$XDG_STATE_HOME/pneu/attention/`, keyed by message-id,
  written like the send log, and lieer and notmuch never hear of them.
- **A thread has one attention,** the highest among its inbox messages,
  worked out before a list is cut into pages; a thread is in exactly one
  list. Inbox is `now` and `today`, Later and Noise are lists of their own.
  Mail not yet judged shows as `today` and never buzzes. The bar counts
  unread threads at `now`, and status.json carries a count per level
  alongside the unread count it has now.

### Deciding

In this order; the first that answers wins.

1. **The user's rule for this sender,** made by a correction (below).
2. **Rules from headers.** `X-GitHub-Reason` of `review_requested`,
   `mention`, `assign` and the like is `notification` at `today`, every
   other reason `later`. A known correspondent with no list headers is
   `person` at `now`. Both are final. `List-Id`, `List-Unsubscribe` or
   `Precedence: bulk` is `bulk` at `later`, and anything else `today`, but
   only until a model says otherwise.
3. **The model,** for whatever no final rule claimed: telling a newsletter
   from a notice nobody needs is exactly its job. Its answer is kept for
   that message and never becomes a rule: at about a thirtieth of a cent a
   message (the CLI's own estimate, measured) there is nothing to save, and
   a sender who could train a rule could suppress someone else's mail by
   borrowing their `List-Id`.

- **Who sent it is the DKIM signature's word.** `internal/unsub`'s verifier
  (docs/actions.md) must find a signature that covers From and whose `d=`
  is the From address's domain or a parent of it short of a public suffix
  (docs/attention.md, "Who sent it"), on a message with exactly one From
  mailbox.
  Gmail's `Authentication-Results` is not consulted: nothing in the message
  proves it is Gmail's. A GitHub header counts only under `github.com`'s
  signature. A known correspondent is an address the user has written *to*
  (To of sent mail, not Cc or Bcc), not their own.
- **Only a rule can say `now`, and only for a verified sender.** The model
  sets kind, and attention up to `today`; a rule on an unverified message is
  capped at `today` too. A stranger therefore never buzzes, however the mail
  reads, and a real first contact waits in `today`. Chosen because the
  alternative lets a phish buzz the phone by sounding urgent.
- **No verdict is not `later`.** A model that is down, over its limit or
  answering nonsense leaves the message at `today`.
- **Correction is two acts.** One sets the attention of the thread's
  messages, as rendered, and marks them the user's so nothing overwrites
  them. The other, offered beside it and showing the exact address or list
  it will bind, makes it a rule for that sender. Both undo.

### The model is a command

- **Contract:** one message in on stdin (never argv), one JSON object out,
  `{"kind": …, "attention": …}`, parsed by token: both keys once, enum
  values, nothing after. Anything else is no verdict.
- **Input:** From, To, Cc, Subject, Date, List-Id and the first 2,000 runes
  of the message's inline text/plain part; no attachments. Mail with no
  plain part sends its HTML part's visible text in its place, hidden text
  left out (docs/attention.md, "As built: text for HTML-only mail").
- **Backends, a closed set.** `claude`: a fixed argv, `claude -p --safe-mode
  --setting-sources "" --tools "" --strict-mcp-config --system-prompt …
  --output-format stream-json --json-schema … --model haiku
  --no-session-persistence`. `exec`: the path of the user's own program
  meeting the contract, trusted as the user's, which is how a local model
  plugs in. `codex exec` fits the same shape and isn't built. pneu opens no
  connection for any of them: the vendor's unmodified CLI does, under the
  user's own login, and pneu never reads its token. A CLI and not an SDK
  because of the stdlib rule, and because a subscription login is only for
  the vendor's own binary.
- **Every run proves its own isolation.** `claude --bare` reads only an API
  key, never the subscription login, so isolation is `--safe-mode`.
  Measured 2026-12-11: with it the run carried no CLAUDE.md, no hook output
  and no MCP server (1,278 input tokens against 3,030 without; a canary word
  from the user's instructions absent), in 1.7 seconds. The adapter reads
  the run's own envelope every time: its tool list must be the structured
  output alone, its MCP list empty, its input within a bound for the message
  sent, and it runs with a built environment (no inherited `ANTHROPIC_*`,
  so nothing redirects where mail goes) from an absolute path. A run that
  fails any of these gives no verdict and turns the backend off with a
  reason the account view shows.
- **Opt-in per account, off by default.** The config names the backend, so
  it says where that account's mail goes, and the account view shows it. The
  author's two accounts, work included, go to a hosted model.
- **Running it:** an empty temp directory as cwd, one call at a time per
  account, 60 seconds, its own process group reaped on every exit, bounded
  output. Attempts are a ledger on disk, reserved before launch and keyed by
  account, message and prompt version, so a restart or a failure never
  re-sends and a daily cap holds across restarts; new mail goes ahead of
  backfill, failures back off, and backfill is the current inbox only.
  Headless calls draw on the same subscription limits as interactive use.
- **The sender is the adversary,** as in docs/actions.md. One message per
  call, so mail can only misjudge itself; no tools; a closed output; and the
  `now` rule above.

### The phone is pneu

Not the Gmail app reading synced labels (iOS can't notify on one, and it
breaks the line above), not a relay such as ntfy or Pushover (a third party
reads sender and subject, and it is thrown away once the page exists), not a
native app (an Apple developer account and a Mac). Gmail stays installed
with notifications off, for forwarding and attachments and as the fallback.

- **A third listener,** beside loopback and the peer link. It binds the
  node's tailnet addresses as the peer listener does, and serves HTTPS with
  the node's `ts.net` certificate from tailscaled (a new LocalAPI call; the
  client makes only `status` and `whois` today). Certificates are logged
  publicly, so the machine's tailnet name becomes public.
- **Identity is two things:** whois on every connection must name a paired
  phone (its StableID in a file written by a `pneu phone` command under a
  lock, as `peers.json` is), and the browser holds a session cookie set at
  pairing. whois says which device, the cookie which browser on it. Host and
  Origin are exact, mutations are POST, and the routes come from the table
  under a flag of their own with their own policy classes. Server only: a
  phone never talks to a client daemon.
- **Not `tailscale serve`.** It would turn identity into a proxy's header on
  a loopback request, and localhost is not a boundary.
- **Layout:** the portrait stack exists. Touch needs a visible control for
  everything a key does.

### Web push

- Standard Web Push (RFC 8030, 8291, 8292), as Campfire uses, written on the
  stdlib (`crypto/ecdh`, `crypto/ecdsa`, `crypto/hkdf`, AES-GCM) and held to
  RFC 8291's own example. No dependency, no account anywhere.
- The payload (sender name, subject, the thread's path, a badge count) is
  encrypted to the phone's keys. Apple relays ciphertext and learns only
  timing and size.
- **The service worker handles `push` and `notificationclick` and never
  `fetch`.** That is what "no service worker" becomes on the phone's origin:
  the rule's reason is a worker that outlives a fix by serving stale pages,
  and one that intercepts nothing can't. `pneu.localhost` keeps `worker-src
  'none'`. AGENTS.md changes when this lands.
- The subscription's endpoint comes from the browser, so the server posts
  only to a fixed host list (Apple's first), HTTPS, no redirects, no proxy,
  reading only the status (gone drops the subscription): `internal/google`'s
  shape.
- iOS wants the page installed to the Home Screen, permission asked from a
  tap, and a visible notification for every push, so one can't be withdrawn
  when the mail is read at the desk. Verify on the device.
- Delivery doesn't need the tailnet; opening the thread does.
- **What buzzes:** a thread's first arrival at `now`, still unread, recorded
  when the mail arrives so a correction, a replay or backfill never buzzes
  old mail; and an account going sick (an expired token is the failure that otherwise stops
  mail silently).
- **A dead server is silent, and silence looks like no mail.** The daily
  digest of `later` goes out as a push at a fixed hour and is the heartbeat:
  its absence says something between the server and the phone is broken,
  not what.

### Order

Each step needs the one before.

1. **Verdicts without a model:** the state file, sender verification, the
   header rules, the lists, correction and its rules, the bar's count.
   Useful alone, and it shows how much is left for a model.
2. **The model command.**
3. **The phone listener,** pairing and the touch layout.
4. **Web push,** which needs step 3's origin.
5. **The digest.** After that, if the buckets hold: waiting on a reply (sent
   mail with a question and no answer), and a line of what a message wants
   in place of its snippet.

Not planned: drafted replies, and any archive, trash or unsubscribe a person
didn't ask for.

### Where it stands

Paused 2026-12-12 with steps 1 to 4 built, reviewed and running: verdicts
and rules, the model command, the phone listener with its touch pages, and
Web Push through to notifications about mail (docs/phone.md's own build
order, steps 1 to 5; each "As built" section there says what was taken
and why). A session picking this up starts here.

**Local inbox on the phone** (2026-12-14). The phone experiment under
way is [docs/phone-local.md](docs/phone-local.md): a mail-free shell at
`/phone/app/` that a second service worker serves from the phone, with
the first page of Inbox kept locally. Its step 0 (the launch lab,
`scripts/phonelab`) and its four decisions are done, and so is all of
step 1: 1a (the shell's routes, policy classes and the two-path worker
gate), 1b (the worker, the shell page that registers and admits
itself, the two-pair rule in the page scripts, a browser lifecycle test
and the corpus's worker checks) and 1c (the check-in at
`/phone/checkin`, the shell retiring itself on a reset, no session, a
shell too old or a rollback, and pairing's clean start). All three are
on main and in the running service; nothing on the owner's phone uses
them until a new icon is made at step 4. The doc's "As built" sections
say what holds and which test holds it.

1c departed from the design in three ways, each in "As built: 1c".
phones.json keeps its format: a reset's count is in a file the daemon
owns, `phone/resets.json`, because a new phones.json version made the
rollback the check-in exists for unreachable (an older pneu refuses the
file). So `pneu phone reset` needs the running pneu, as before 1c, and
closes no connection. The mark the check-in answers is a string, a hash
of the pairing's session and that count, compared only for equality.
And pairing clears the origin by arming `Clear-Site-Data` for the page
after Continue, not on Continue's 303, which WebKit ignores. The
section's "Known and accepted" lists four small things left, one of
which (a second document recording a mark another just forgot) step 2's
erase generation closes.

Step 2 is built too, on main and in the running service the same day:
2a, Inbox's first page as a deterministic JSON snapshot at
`/phone/snapshot` (the page's own list by one function, `listData`) with
its SHA-256 in the check-in; and 2b, the shell fetching it, keeping a
copy in IndexedDB for at most 7 days, proving it against that hash,
drawing it as text in the look of docs/phone-native.md, and "Erase this
phone's copy". "As built: 2a" and "As built: 2b" say what holds and
which test holds it. What the owner should know of it:

- Each row carries up to 240 code points of its newest matched
  message's plain text (two-line snippets, from phone-native's "What was
  chosen"), so that much of a message's words is on the phone for up to
  7 days. The local-inbox design had left snippets unconfirmed; the
  owner confirmed them 2026-12-14.
- Three rulings made while fixing it, which he confirmed the same day:
  after Erase the page still checks
  in and still retires, but fetches and stores no mail for that load; a
  copy is shown as current only while the server's latest answer
  matched it; a failed Erase keeps the rows and the button and says so.
- A row is a plain link to its thread online. Acting on a row from the
  copy, the handoff and Back are step 3. The snapshot marks a row
  `heavy` when the phone can't act on it from the copy (too many ids,
  or ids the shell wouldn't take), and carries no mark for an account
  still in its first pull, so step 3's sheet must expect `/tag`'s 409.
- Outside the piece: the attention scan could loop until its timeout
  when mail arrived between its chunks (fixed, `TestAttentionScanEnds`),
  and `Checker.Check` now fails any `Access-Control-Allow-*` header.

Step 3 has a contract, written and reviewed before any code
(docs/phone-local.md "Step 3: the contract"), and is three pieces. 3a is
built and on main (2026-12-15): the event stream, reconciling, and a held
row's sheet with its writes, its Undo and the attention chooser ("As
built: 3a"). Two reviews and two fix rounds shaped it; the second round
(4acf890) was reviewed with 3b. 3b is built too (2026-12-15): a tap's
handoff to its thread, Back, and the floating controls ("As built: 3b"),
with two fix rounds. The corpus caught what the first of them broke on
the online thread page, so a fix round that touches app.js runs it
(Chromium's takes 20 seconds). 3c is built (2026-12-15): a swipe left
archives a row, and the inbox pulled past its top syncs ("As built:
3c"), with one fix round. Step 3 is done; next is step 4, the owner's
iPhone, which is also the only place a pull can be seen: no engine here
drags a page past its top. For the owner to know:

- A row acts once the server has vouched for its snapshot since the page
  last came to the front, not only while the list is current: else the
  second archive of a run would be refused.
- "Erase this phone's copy" doesn't take back mail actions already asked
  for: they are sent, and the toast's Undo works, without a subject.
- While what is drawn isn't the server's last word (an account that
  can't be read), a visible page checks in again, about once a minute at
  the slowest.
- While a thread opens, no mail action starts from the list; a load
  still out after ten seconds gives the list back, and a new version
  waiting to reload then takes its place. With the connection in doubt
  and a write still saving, a tap can wait four seconds.
- To judge on the phone: the pull's mark at the navigation row's right
  end, beside the large title (`#nav` and `#nav-mark` in shell.css), whether 72px is the right pull (`PULL_PX` in
  shell-act.js), the swipe beside the scroll and the back gesture, and
  that the tap right after a swipe opens its row (which finger iOS says
  a click is of is unknown).

How it has been built, and should go on:

- In the worktree `../pneu-local` on branch `phone-local`, rebased onto
  main and landed by `git merge --ff-only`; then rebuild and restart
  the service. Sessions `trackers` (remote images on the phone next:
  the `/img` routes gain `Phone`, and the corpus's harness pages) and
  `ios-design` (the look outside the shell; `web/static/phone-tokens.css`
  becomes the shell's third file when it reaches main) share the
  checkout: tell each what a piece touches before it starts, and send
  the hash when it lands.
- One fresh Opus implementer per brief and per fix round. After each
  build: Codex for lifecycle, caching, the scripts and the tests, worded
  as functional correctness, and an independent reviewer for admission,
  the worker gate, the policy classes and the trust rules, told to probe
  by test and by mutation. Codex declined those areas twice on 1a.
  On 1b the two together found a launch that stayed blank for good in
  WebKit, a redirect that turned a cross-site visit into a same-origin
  one, and five rules no test held. On 1c they found the unreachable
  rollback and the ignored 303 above, and a second Codex pass over the
  fixes found a mark that could repeat across pairings and a node
  harness whose fakes let wrong code pass; a fix commit gets a pass of
  its own when it touched pairing or a file format. On step 2 Codex
  read each half as it landed and the reviewer both together: Codex
  found the scan that didn't end, a check-in a slow scan could hold
  past the phone's patience, expired mail left on screen by a storage
  failure and an Erase that a late answer could undo; the reviewer
  found admission and the trust rules sound and the text-only and
  storage tests to be denylists. The step's fix commits (5425512,
  d944216, e4850f5, 649788e) had the full checks and no review pass of
  their own.
- The browser rig's WebKitGTK uses a persistent data manager under its
  temporary HOME. An ephemeral one drops Cache Storage entries while
  the origin is idle and swallows writes, which read as a lost offline
  launch.
- Before a merge: `go vet`, the four test packages, `node --test
  web/*.test.js shell/*.test.js`, `omarchy plugin validate .`,
  `PNEU_SHELL_BROWSER=chromium,webkit go test -run
  '^TestShellWorkerBrowser$' ./internal/web`, and the hostile corpus
  with `-v` (a plain `ok` doesn't say an engine ran).

The lab is finished (2026-12-15); nothing needs its icons on the
owner's phone. Run 9 passed: the copy, the shell's files and the worker
were all there the next morning, in airplane mode. The trace says iOS's
own check of a worker script carries `Service-Worker: script` and the cookie, and
the owner allowed it on the two worker paths the same day
(`phoneWorkerCheck`; docs/phone-local.md, "The next morning" and "What
it means"). More samples of the long wait after idle weren't taken, the
owner's choice, and its cause is still not known.

Open, none of it holding step 3 up. On the device at step 4: how iOS
treats a registration made just after a worker retires itself (the
engines differ; "As built: 1b"); whether iOS honours `Clear-Site-Data`
on the page after pairing; whether its storage keeps the shell and
the copy through days with no launch (run 9 shows a night, its longest
stretch with no load under ten hours); and whether iOS installs a newer
worker its own check finds.

**The phone, at home on iOS** (2026-12-14). The phone's look is
redesigned from iOS's conventions and not the desk's:
[docs/phone-native.md](docs/phone-native.md), chosen by the owner from
the mock-ups in `docs/mockups/phone-native/`. Everything outside the
list is built and on main the same day: the tokens
(`web/static/phone-tokens.css`, which the local inbox's shell links
too), the thread, the sheets, the toast and the dialogs, page
transitions, Archive opening the next thread, plain text unwrapped, the
launch images' grounds; that doc's "As built" says what was taken and
what the reviews changed. The list's look lands in the shell above.
What it owes is the owner's trial on the iPhone (the doc's "Verify on
the device"); waiting on the shell's list by his ruling: swipe to
archive and pull to sync. Since 2026-12-22 a swipe left is Trash on a
row whose mail usually gets that (the strip's rule, a GitHub notice in
Today) and Archive on any other, in the shell and on the online Inbox,
Later and Noise, and since 2026-12-31 a swipe right is one step out
(Inbox's row to Later, Later's to Noise, Noise's to Spam): that doc's "The
swipe, by the mail". The same day a sideways drag of the floating controls
between those lists was built, tried and taken out ("Dragging the
controls, tried"), and an empty list's mark became a dial between them
("The empty mark turns"). Named then and not built: a menu item picked by holding, sliding and letting
go; a pull past the end for the next thread or page; the viewer's images
by swipe.

**The inbox pass** (docs/inbox.md, decided 2026-12-13 after a day of
living on the phone) is built, reviewed and running, all five pieces,
2026-12-13: the GitHub rule tells a bot from a person and an event from
a comment; Inbox is Now, then Today, with Later and Noise folded at its
foot, on both screens; the phone's thread strip is icons; a correction
makes a sender rule by default and shows the sender's recent mail; Later
and Noise say why each row is there and have Archive all. Each piece had
a fresh implementer, one Codex review after, and a fresh implementer for
the fixes; each "As built" section at the doc's end says what was taken,
what wasn't and why. Reading only: nothing about sending. What it owes
is the owner's trial on both screens; nothing is next until that says
what is: the tube's counts as totals if the two numbers grate, the
digest only if Later still needs it once it can be emptied.

**Later and Noise off the page** (docs/inbox.md, 6, decided 2026-12-20
after that trial) is built, reviewed and running, 2026-12-20: the fold is
gone from both screens; the tube's keys run 1 to 8 top to bottom, Later
`2` and Noise `3`, and Later's count is every thread it holds (the
status document's `laterThreads`), Noise's none; on the phone a capsule
where the views button was is the views and one tap to Later with its
count, on the shell and on the online Inbox, Later and Noise, and the
sheet lists Later and Noise under Inbox. The digest was turned down
there. A client older than this shows no count on Later until `pneu
update`. What it owes is the owner's trial on both screens.

Not built:

- **The digest** (step 5 here, step 6 in docs/phone.md): one notification
  at a fixed hour, its own ledger beside `buzzed.json` and `sick.json`.
  Designed, not started, and no longer next: decide once Later can be
  emptied whether it is needed at all.
- **Sending from the phone.** Designed 2026-12-17 in
  [docs/phone-compose.md](docs/phone-compose.md) (new message, Reply,
  Reply All and files as iOS Mail's card; a send settled, never resent,
  after iOS suspends it; an identical message refused for 24 hours on
  both screens). Built and running 2026-12-18 (0914ccc): the server
  (settle, the phone's JSON answers, the duplicate refusal, the long
  routes' deadlines) and the card (the pending flag and settling,
  draft writes under one Web Lock, a draft's files in one box), each
  with three review rounds; the doc's "As built" sections say what
  holds and which test holds it. What it owes is the owner's trial on
  the iPhone: that doc's "Verify on the device". Unsubscribe on the
  phone stays off: a mailto unsubscribe is a send it doesn't cover.
- **Later,** as above: waiting on a reply, the line of what a message
  wants. Also named in docs/attention.md "Not built": `codex` as a
  backend (the sweep is the inbox pass's Archive all).

Built, and owed a check on a real iPhone (the lists are docs/phone.md's
"On the iPhone (owner's checks)" under each step; what was confirmed on
the device is recorded there):

- Step 3c, the touch controls: the top bar against iOS's blurred status
  area, press-and-hold, Undo, Back, search with the keyboard up.
- Step 3b, mail: images and a PDF, live updates, catching up after the
  app was in the background, a link opened from another app.
- Step 5a, the rest: notifications off and on again, `pneu phone reset`.
- Step 5b, all of it: a real buzz, its tap opening the thread signed in,
  whether a repeat replaces without a second alert (tag and Topic), the
  sick-account notification.

The owner's to decide:

- An unreadable record in the send log (a file that won't parse or
  lacks a field) makes the log "unsure": every fresh send, desk and
  phone, is refused until the file is removed by hand; the log names
  the file. That errs toward never sending twice. The alternative is
  setting such a file aside automatically, with a warning
  (docs/phone-compose.md, "Second review fixes" of piece 1).

- Whether `pneu phone confirm` stays. Its number doesn't hold against
  script running in the phone's own origin (docs/phone.md, "Accepting a
  subscription"); it proves the path and stops anything that can't draw
  on the phone's screen.
- Decided 2026-12-13: a bot's GitHub notice never buzzes (`today` at
  most), a person's mention or review request does, an event with no
  words is Noise (docs/inbox.md, 1).
- The phone's taste choices: icons on the thread's strip (words until
  docs/inbox.md 3), the 500 ms hold, 15 px text, the 10-second toast.

Loose ends, none blocking:

- The phone's page refuses Trash from Spam and Spam from Trash.
- A phone-listener page wide enough for the split opens a thread in
  place with no strip: the list's document has none. Ordinary phone
  widths never split (docs/inbox.md "As built: 3", P3).
- Inbox over two accounts where one isn't sorted can skip or repeat a
  thread across a page boundary when three or more of that account's
  threads share a timestamp there: its prefix comes in notmuch's order
  and the merge breaks the tie by thread. Older than the sections
  (docs/inbox.md "As built: 2", R1); the fix is to fetch through the tie.
- The desk's Undo toast takes back the newest action, not its own (the
  phone's takes its own).
- A real suspend and resume of the server has never been tested; the
  wake paths are tested against a stepped clock.
- A client machine needs `pneu update` to meet this build.
- From the second review of the buzz (docs/phone.md "As built: step 5b",
  its review fixes), each judged safe to leave:
  - Turning notifications off, or confirming a replacement, waits five
    seconds for the old subscription's sends and then answers anyway. A
    send still unwinding is cancelled and its last check refuses to
    transmit, so nothing goes out; only the "joined" claim is early.
  - A wake resets the arrival queue and the failing clocks after it has
    joined the old sends, not at the generation change: an arrival
    queued during that join can be dropped, or a failure from before the
    sleep counted.
  - A sick notification checks its observation before the build, not in
    the final check, so one can cross a recovery by that window.
  - `phone-notify-confirm` waits two seconds on the control socket and a
    replacement's join can take five: the command can say "outcome
    unknown" for a confirmation that succeeded.
  - The 30-minute failing clock is wall time; a clock stepped back
    delays the alert. The listener's awake clock would fit.

## Build order

1. **Substrate** — OAuth clients, `gmi init` both accounts, full pull, one notmuch
   config per account. Zero code; gates everything.
2. **Read path** — merged list → thread view → sanitized HTML + part endpoint,
   with the Host/Origin/token checks from day one. The riskiest code, first.
3. **Triage and sync** — tag actions on message-id lists, mark read, undo, the
   sync ticker, debounced push, per-account mutex and write retry, SSE.
4. **Desktop glue** — scratchpad slot, bar widget, theme hook (first in the author's dotfiles;
   moved here, generalized, on 2026-09-25 — see Distribution).
5. **Reply and compose.**
6. **Live on it.** The Gmail PWAs stay docked until pneu earns the slot.

## Distribution

Nothing is published until it has been lived on as a stock install: the author's
machine runs exactly what INSTALL.md produces, with his dotfiles adding only
layout (a scratchpad slot pointed at `pneu open`).

- **Now: clone and follow INSTALL.md**, usually by handing it to a coding
  agent. The document is written for a reader that doesn't trust the repo: an
  Audit section states each security claim with the command that checks it,
  every step is a visible command (no install script, nothing piped from the
  network), human-only steps (the Google consent screen) are marked, and every
  installed file is a copy, so a later `git pull` changes nothing that runs
  until a deliberate reinstall. The bar widget is the one link: Omarchy loads
  plugins from its own directory.
- **Next: in-app onboarding** (Later, above; first pass in
  docs/onboarding.md). It decides how much of INSTALL.md's account setup the
  app absorbs; the first pull's progress and a usable inbox within minutes are
  the parts only the app can do well.
- **Then: publish.** A public repo that `omarchy plugin add` can clone for the
  widget, and an AUR package (`pneu`, depending on `notmuch` and `lieer`) that
  installs the binary, unit, desktop entry and hook to system paths. The
  package owns files, not accounts: OAuth and first pull stay per user. With a
  package, INSTALL.md collapses to its Audit section and account setup.
- **Undecided:** whether strangers can use lieer's shared OAuth client or
  must make their own (Testing-mode token expiry, the unverified-app user
  cap). Own client is the documented path until that's settled.
